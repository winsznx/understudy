// Package pushover sends the owner's phone notifications (PRD 10.12, F11).
// The connector adds the app token; Understudy sends the user key and the
// message.
package pushover

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/winsznx/understudy/internal/gateway"
)

// Pushover's field limits, in characters.
const (
	MaxTitle    = 250
	MaxMessage  = 1024
	MaxURL      = 512
	MaxURLTitle = 100
)

// Priorities Understudy uses. Priority 2 (emergency) needs retry/expire
// parameters and is refused.
const (
	PriorityNormal = 0
	PriorityHigh   = 1
)

// Retry policy (F11 AC2): 5xx only, at most 3 retries, at least 5 s apart.
const (
	maxRetries     = 3
	DefaultBackoff = 5 * time.Second
	maxConcurrent  = 2
)

// Client sends notifications.
type Client struct {
	gw *gateway.Client
	// Quiet reports whether t is inside the owner's quiet hours. Nil means
	// never quiet.
	Quiet func(t time.Time) bool
	// Now is replaceable in tests.
	Now func() time.Time
	// Backoff is the first retry delay, doubled each retry. Values under
	// DefaultBackoff are raised to it.
	Backoff time.Duration
	// Sleep is replaceable in tests.
	Sleep func(context.Context, time.Duration) error

	sem chan struct{}
}

// New returns a client with the F11 limits.
func New(gw *gateway.Client) *Client {
	return &Client{
		gw:      gw,
		Now:     time.Now,
		Backoff: DefaultBackoff,
		Sleep:   sleepCtx,
		sem:     make(chan struct{}, maxConcurrent),
	}
}

// Message is one notification.
type Message struct {
	// User is the owner's user key. It is never logged.
	User     string
	Title    string
	Message  string
	URL      string
	URLTitle string
	Priority int
}

// Result is a sent (or suppressed) notification.
type Result struct {
	// Request is Pushover's request id, recorded for support.
	Request string
	// Suppressed is true when quiet hours held back a priority 0 message.
	Suppressed bool
	// DroppedURL is true when the URL was over MaxURL and left out, since a
	// cut URL would point somewhere else.
	DroppedURL bool
	// Tries counts requests sent.
	Tries int
}

// APIError is a Pushover failure with its errors array word for word.
type APIError struct {
	Status  int
	Errors  []string
	Request string
	Err     *gateway.Error
}

func (e *APIError) Error() string {
	if len(e.Errors) == 0 {
		return e.Err.Error()
	}
	return fmt.Sprintf("pushover %d: %s", e.Status, strings.Join(e.Errors, "; "))
}

func (e *APIError) Unwrap() error { return e.Err }

// MonthlyLimitError is Pushover's 429: the app's monthly messages are used
// up (E10). ResetAt is zero if Pushover didn't say when they reset.
type MonthlyLimitError struct {
	ResetAt time.Time
	Body    string
}

func (e *MonthlyLimitError) Error() string {
	if e.ResetAt.IsZero() {
		return "pushover: monthly message limit reached"
	}
	return "pushover: monthly message limit reached until " + e.ResetAt.UTC().Format(time.RFC3339)
}

// Send delivers m, applying field limits, quiet hours and the retry policy.
func (c *Client) Send(ctx context.Context, m Message) (*Result, error) {
	if m.User == "" {
		return nil, errors.New("pushover: no user key")
	}
	if m.Priority < -2 || m.Priority > 1 {
		return nil, fmt.Errorf("pushover: priority %d isn't supported", m.Priority)
	}
	res := &Result{}
	if m.Priority == PriorityNormal && c.Quiet != nil && c.Quiet(c.now()) {
		res.Suppressed = true
		return res, nil
	}
	form := url.Values{
		"user":     {m.User},
		"title":    {Truncate(m.Title, MaxTitle)},
		"message":  {Truncate(m.Message, MaxMessage)},
		"priority": {strconv.Itoa(m.Priority)},
	}
	if m.URL != "" {
		if utf8.RuneCountInString(m.URL) > MaxURL {
			res.DroppedURL = true
		} else {
			form.Set("url", m.URL)
			if m.URLTitle != "" {
				form.Set("url_title", Truncate(m.URLTitle, MaxURLTitle))
			}
		}
	}
	body := []byte(form.Encode())
	delay := c.Backoff
	if delay < DefaultBackoff {
		delay = DefaultBackoff
	}
	for {
		res.Tries++
		resp, err := c.post(ctx, "/1/messages.json", body)
		if err == nil {
			if resp.Status == http.StatusTooManyRequests {
				return nil, limitError(resp)
			}
			req, perr := parseStatus(resp)
			res.Request = req
			return res, perr
		}
		var ge *gateway.Error
		retry := errors.As(err, &ge) && ge.Err == nil && ge.Status >= 500
		if !retry || res.Tries > maxRetries {
			return nil, wrap(err)
		}
		if err := c.sleep(ctx, delay); err != nil {
			return nil, wrap(ge)
		}
		delay *= 2
	}
}

// Validation is POST /1/users/validate.json's answer.
type Validation struct {
	Devices  []string `json:"devices"`
	Licenses []string `json:"licenses"`
}

// ValidateUser checks the owner's user key.
func (c *Client) ValidateUser(ctx context.Context, user string) (*Validation, error) {
	resp, err := c.post(ctx, "/1/users/validate.json", []byte(url.Values{"user": {user}}.Encode()))
	if err != nil {
		return nil, wrap(err)
	}
	if _, err := parseStatus(resp); err != nil {
		return nil, err
	}
	var v Validation
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		return nil, fmt.Errorf("pushover: unexpected validate response (%v): %s", err, resp.Body)
	}
	return &v, nil
}

// Limits is GET /1/apps/limits.json's answer.
type Limits struct {
	Limit     int       `json:"limit"`
	Remaining int       `json:"remaining"`
	ResetAt   time.Time `json:"-"`
}

// Limits reads the app's monthly quota; it is the Setup screen's test call.
func (c *Client) Limits(ctx context.Context) (*Limits, error) {
	resp, err := c.do(ctx, gateway.Request{Path: "/1/apps/limits.json", Attempts: 1})
	if err != nil {
		return nil, wrap(err)
	}
	var out struct {
		Limit     int   `json:"limit"`
		Remaining int   `json:"remaining"`
		Reset     int64 `json:"reset"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, fmt.Errorf("pushover: unexpected limits response (%v): %s", err, resp.Body)
	}
	l := &Limits{Limit: out.Limit, Remaining: out.Remaining}
	if out.Reset > 0 {
		l.ResetAt = time.Unix(out.Reset, 0).UTC()
	}
	return l, nil
}

// post sends one form request with Attempts 1: the gateway retries 429,
// and Pushover blocks IPs that repeat failing requests, so retries are
// decided here instead. 429 is accepted so its headers can be read.
func (c *Client) post(ctx context.Context, path string, body []byte) (*gateway.Response, error) {
	return c.do(ctx, gateway.Request{
		Method:   http.MethodPost,
		Path:     path,
		Header:   http.Header{"Content-Type": {"application/x-www-form-urlencoded"}},
		Body:     body,
		Attempts: 1,
		OK:       []int{http.StatusOK, http.StatusTooManyRequests},
	})
}

func (c *Client) do(ctx context.Context, req gateway.Request) (*gateway.Response, error) {
	if c.sem == nil {
		return nil, errors.New("pushover: client not built with New")
	}
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.sem }()
	return c.gw.Do(ctx, gateway.RolePushover, req)
}

// parseStatus reads {"status":1,"request":…}. A 200 with status other than
// 1 is still a failure.
func parseStatus(resp *gateway.Response) (string, error) {
	var out struct {
		Status  int      `json:"status"`
		Request string   `json:"request"`
		Errors  []string `json:"errors"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return "", fmt.Errorf("pushover: unexpected response (%v): %s", err, resp.Body)
	}
	if out.Status != 1 {
		return out.Request, &APIError{
			Status:  resp.Status,
			Errors:  out.Errors,
			Request: out.Request,
			Err:     &gateway.Error{Role: gateway.RolePushover, Method: http.MethodPost, Status: resp.Status, Body: string(resp.Body)},
		}
	}
	return out.Request, nil
}

func limitError(resp *gateway.Response) error {
	e := &MonthlyLimitError{Body: string(resp.Body)}
	if v := resp.Header.Get("X-Limit-App-Reset"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			e.ResetAt = time.Unix(n, 0).UTC()
		}
	}
	return e
}

// wrap turns a Pushover 4xx/5xx into an APIError carrying its errors array.
func wrap(err error) error {
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Status == 0 {
		return err
	}
	var out struct {
		Request string   `json:"request"`
		Errors  []string `json:"errors"`
	}
	if json.Unmarshal([]byte(ge.Body), &out) != nil || len(out.Errors) == 0 {
		return ge
	}
	return &APIError{Status: ge.Status, Errors: out.Errors, Request: out.Request, Err: ge}
}

// Truncate cuts s to at most n characters, ending with "…" when cut, and
// never splits a character.
func Truncate(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	cut := strings.TrimRight(string(runes[:n-1]), " \t\n")
	return cut + "…"
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return sleepCtx(ctx, d)
}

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
