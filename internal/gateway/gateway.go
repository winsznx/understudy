// Package gateway is the single HTTP client for third-party calls made through
// the Sprites connector gateway:
//
//	https://api.sprites.dev/v1/gateway/<provider>/<connection_id>/<path>
//
// Calls must come from inside a Sprite; the gateway identifies the caller by
// Fly's request signature and attaches the stored credential. No credential
// ever passes through this package, except the documented V-1 fallback, where
// the keeper calls the Sprites API directly with UNDERSTUDY_SPRITES_TOKEN.
package gateway

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const DefaultBase = "https://api.sprites.dev"

// Role is the job a connector does for Understudy.
type Role string

const (
	RoleSprites   Role = "sprites"
	RoleBox       Role = "box"
	RoleTypeSafe  Role = "typesafe"
	RoleOllama    Role = "ollama"
	RolePushover  Role = "pushover"
	RoleDiscourse Role = "discourse"
)

// Roles lists every role in the order the Setup screen shows them.
var Roles = []Role{RoleSprites, RoleBox, RoleTypeSafe, RoleOllama, RolePushover, RoleDiscourse}

// Timeouts per provider. A request's own Timeout overrides these.
var defaultTimeouts = map[Role]time.Duration{
	RoleSprites:   30 * time.Second,
	RoleBox:       120 * time.Second,
	RoleTypeSafe:  5 * time.Second,
	RoleOllama:    30 * time.Second,
	RolePushover:  15 * time.Second,
	RoleDiscourse: 20 * time.Second,
}

// fallbackTimeout covers roles with no entry in defaultTimeouts, such as a
// separately registered Box upload connection.
const fallbackTimeout = 60 * time.Second

// Error keeps the provider's status and body so the board can show them word
// for word.
type Error struct {
	Role   Role
	Method string
	Path   string
	Status int
	Body   string
	Err    error
	// RetryAfter is the provider's Retry-After hint on a 429.
	RetryAfter time.Duration
	// Header holds the response headers, for providers that put reset times
	// or exit codes there.
	Header http.Header
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s %s %s: %v", e.Role, e.Method, e.Path, e.Err)
	}
	return fmt.Sprintf("%s %s %s: %d %s", e.Role, e.Method, e.Path, e.Status, strings.TrimSpace(truncate(e.Body, 512)))
}

func (e *Error) Unwrap() error { return e.Err }

// Plain is the short form shown to the owner: "401 Unauthorized" plus the
// provider's message, or the transport error.
func (e *Error) Plain() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	msg := strings.TrimSpace(truncate(e.Body, 300))
	text := fmt.Sprintf("%d %s", e.Status, http.StatusText(e.Status))
	if msg != "" {
		text += ": " + msg
	}
	return text
}

// Retryable reports whether the error is worth retrying unchanged: transport
// errors, 429 and 5xx. 4xx responses are never retried unchanged.
func (e *Error) Retryable() bool {
	if e.Err != nil {
		return !errors.Is(e.Err, context.Canceled)
	}
	return e.Status == http.StatusTooManyRequests || e.Status >= 500
}

// StatusOf returns the HTTP status inside err, or 0.
func StatusOf(err error) int {
	var ge *Error
	if errors.As(err, &ge) {
		return ge.Status
	}
	return 0
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Request is one call. Body is a byte slice so retries can replay it.
type Request struct {
	Method  string
	Path    string // provider path, starting with "/"
	Query   url.Values
	Header  http.Header
	Body    []byte
	Timeout time.Duration
	// Attempts caps tries for retryable errors. 0 means the client default.
	Attempts int
	// Stream returns the response with its body open. The caller closes it.
	// Streamed requests are never retried after headers arrive.
	Stream bool
	// OK lists accepted statuses. Empty means any 2xx.
	OK []int
}

// Response is a completed call.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// Raw is set only for Stream requests.
	Raw *http.Response
}

// Client sends requests through the gateway.
type Client struct {
	HTTP *http.Client
	// Base is the gateway origin, normally https://api.sprites.dev.
	Base string
	// SpritesToken, when set, sends RoleSprites calls straight to Base with a
	// Bearer token instead of through a connector (V-1 fallback).
	SpritesToken string
	// Attempts is the default try count for retryable errors.
	Attempts int
	// Backoff is the first retry delay; it doubles each try, with jitter.
	Backoff time.Duration
	// Sleep is replaceable in tests.
	Sleep func(context.Context, time.Duration) error

	dir *Directory
}

// New returns a client with production defaults.
func New(dir *Directory) *Client {
	return &Client{
		HTTP:     &http.Client{},
		Base:     DefaultBase,
		Attempts: 5,
		Backoff:  time.Second,
		Sleep:    sleepCtx,
		dir:      dir,
	}
}

// Directory returns the connector directory used to resolve roles.
func (c *Client) Directory() *Directory { return c.dir }

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// URL returns the full URL a request for role and path goes to.
func (c *Client) URL(role Role, path string) (string, error) {
	if role == RoleSprites && c.SpritesToken != "" {
		return strings.TrimRight(c.Base, "/") + path, nil
	}
	if c.dir == nil {
		return "", fmt.Errorf("no connector directory")
	}
	conn, ok := c.dir.Get(role)
	if !ok || !conn.Connected {
		return "", &NotConnectedError{Role: role}
	}
	return strings.TrimRight(conn.BaseURL, "/") + path, nil
}

// NotConnectedError means no usable connector exists for a role.
type NotConnectedError struct{ Role Role }

func (e *NotConnectedError) Error() string {
	return fmt.Sprintf("%s isn't connected", e.Role)
}

// Do sends req for role, retrying transport errors, 429 and 5xx with
// exponential backoff and jitter. 4xx responses return at once.
func (c *Client) Do(ctx context.Context, role Role, req Request) (*Response, error) {
	full, err := c.URL(role, req.Path)
	if err != nil {
		return nil, err
	}
	if len(req.Query) > 0 {
		sep := "?"
		if strings.Contains(full, "?") {
			sep = "&"
		}
		full += sep + req.Query.Encode()
	}
	attempts := req.Attempts
	if attempts <= 0 {
		attempts = c.Attempts
	}
	if attempts <= 0 {
		attempts = 1
	}
	timeout := req.Timeout
	if timeout == 0 {
		timeout = defaultTimeouts[role]
	}
	if timeout == 0 {
		timeout = fallbackTimeout
	}

	var lastErr *Error
	delay := c.Backoff
	for try := 1; try <= attempts; try++ {
		resp, gerr := c.once(ctx, role, req, full, timeout)
		if gerr == nil {
			return resp, nil
		}
		lastErr = gerr
		if !gerr.Retryable() || try == attempts || ctx.Err() != nil {
			break
		}
		wait := delay + time.Duration(rand.Int64N(int64(delay)/4+1))
		if gerr.RetryAfter > wait {
			wait = gerr.RetryAfter
		}
		if err := c.sleep(ctx, wait); err != nil {
			break
		}
		delay *= 2
	}
	return nil, lastErr
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

func (c *Client) once(ctx context.Context, role Role, req Request, full string, timeout time.Duration) (*Response, *Error) {
	method := req.Method
	if method == "" {
		method = http.MethodGet
	}
	mkErr := func(status int, body string, err error) *Error {
		return &Error{Role: role, Method: method, Path: req.Path, Status: status, Body: body, Err: err}
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	var body io.Reader
	if req.Body != nil {
		body = bytes.NewReader(req.Body)
	}
	hreq, err := http.NewRequestWithContext(cctx, method, full, body)
	if err != nil {
		cancel()
		return nil, mkErr(0, "", err)
	}
	for k, vs := range req.Header {
		for _, v := range vs {
			hreq.Header.Add(k, v)
		}
	}
	if role == RoleSprites && c.SpritesToken != "" {
		hreq.Header.Set("Authorization", "Bearer "+c.SpritesToken)
	}
	hresp, err := c.HTTP.Do(hreq)
	if err != nil {
		cancel()
		if errors.Is(cctx.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, mkErr(0, "", fmt.Errorf("timed out after %s", timeout))
		}
		return nil, mkErr(0, "", err)
	}

	accepted := statusOK(hresp.StatusCode, req.OK)
	if req.Stream && accepted {
		hresp.Body = &cancelOnClose{ReadCloser: hresp.Body, cancel: cancel}
		return &Response{Status: hresp.StatusCode, Header: hresp.Header, Raw: hresp}, nil
	}
	defer cancel()
	defer hresp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(hresp.Body, 64<<20))
	if err != nil {
		return nil, mkErr(hresp.StatusCode, "", fmt.Errorf("reading response: %w", err))
	}
	if !accepted {
		e := mkErr(hresp.StatusCode, string(data), nil)
		e.Header = hresp.Header
		if hresp.StatusCode == http.StatusTooManyRequests {
			if d, perr := time.ParseDuration(hresp.Header.Get("Retry-After") + "s"); perr == nil && d > 0 {
				e.RetryAfter = d
			}
		}
		return nil, e
	}
	return &Response{Status: hresp.StatusCode, Header: hresp.Header, Body: data}, nil
}

func statusOK(code int, ok []int) bool {
	if len(ok) == 0 {
		return code >= 200 && code < 300
	}
	for _, c := range ok {
		if c == code {
			return true
		}
	}
	return false
}

type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (c *cancelOnClose) Close() error {
	err := c.ReadCloser.Close()
	c.cancel()
	return err
}
