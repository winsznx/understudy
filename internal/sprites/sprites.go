// Package sprites is the typed client for the Sprites API. The keeper calls
// the API directly with its Sprites token, because the platform refuses a
// connector pointing at its own API. Every call goes through
// (*gateway.Client).Do, which adds the token and the retries.
package sprites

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

	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
)

const role = gateway.RoleSprites

// Runtime statuses from SpriteResponse.status. The forum has shown values
// outside the enum (such as "unknown"), so callers must handle anything else.
const (
	StatusCold    = "cold"
	StatusWarm    = "warm"
	StatusRunning = "running"
)

// URL auth modes.
const (
	AuthSprite = "sprite"
	AuthPublic = "public"
)

// Client makes typed Sprites API calls.
type Client struct {
	gw *gateway.Client
}

// New returns a client that sends every call through gw.
func New(gw *gateway.Client) *Client {
	return &Client{gw: gw}
}

// URLSettings is a Sprite's URL access configuration as the API reports it.
type URLSettings struct {
	Auth          string `json:"auth"`
	PrivateAccess string `json:"private_access,omitempty"`
}

// URLSettingsRequest is what create and update accept; private_access is
// read-only in the API.
type URLSettingsRequest struct {
	Auth string `json:"auth,omitempty"`
}

// Sprite is SpriteResponse.
type Sprite struct {
	ID                 string          `json:"id"`
	Name               string          `json:"name"`
	Organization       string          `json:"organization"`
	URL                string          `json:"url"`
	Status             string          `json:"status"`
	CreatedAt          time.Time       `json:"created_at"`
	UpdatedAt          time.Time       `json:"updated_at"`
	LastRunningAt      *time.Time      `json:"last_running_at"`
	LastWarmingAt      *time.Time      `json:"last_warming_at"`
	Labels             []string        `json:"labels"`
	URLSettings        *URLSettings    `json:"url_settings"`
	Version            string          `json:"version"`
	EnvironmentVersion string          `json:"environment_version"`
	Services           json.RawMessage `json:"services,omitempty"`
}

// HasLabel reports whether the Sprite carries label l.
func (s *Sprite) HasLabel(l string) bool {
	for _, x := range s.Labels {
		if x == l {
			return true
		}
	}
	return false
}

// Asleep reports whether the API says the Sprite paused normally.
func (s *Sprite) Asleep() bool {
	return s.Status == StatusWarm || s.Status == StatusCold
}

// ListOptions filters List.
type ListOptions struct {
	Prefix string
	// MaxResults is the page size (1-500). Zero uses the API default.
	MaxResults int
	// Timeout per page. Zero uses the gateway default.
	Timeout time.Duration
	// Attempts per page. Zero uses the gateway default.
	Attempts int
	// FirstPageOnly stops after one page, for health checks that only need
	// to know the API answers.
	FirstPageOnly bool
}

// ListResult holds every Sprite across all pages, plus the counters and
// limits from the last page.
type ListResult struct {
	Org          string
	Sprites      []Sprite
	Running      int
	Warm         int
	Cold         int
	RunningLimit int
	WarmLimit    int
	Pages        int
}

type listPage struct {
	Name                  string   `json:"name"`
	Sprites               []Sprite `json:"sprites"`
	HasMore               bool     `json:"has_more"`
	NextContinuationToken string   `json:"next_continuation_token"`
	Running               int      `json:"running"`
	Warm                  int      `json:"warm"`
	Cold                  int      `json:"cold"`
	RunningLimit          int      `json:"running_limit"`
	WarmLimit             int      `json:"warm_limit"`
}

// maxListPages stops a server that keeps answering has_more from looping the
// keeper forever: 200 pages of 500 is far past any org's Sprite limit.
const maxListPages = 200

// List returns every Sprite, following has_more/next_continuation_token.
func (c *Client) List(ctx context.Context, opts ListOptions) (*ListResult, error) {
	out := &ListResult{}
	seen := map[string]bool{}
	token := ""
	for {
		q := url.Values{}
		if opts.Prefix != "" {
			q.Set("prefix", opts.Prefix)
		}
		if opts.MaxResults > 0 {
			q.Set("max_results", strconv.Itoa(opts.MaxResults))
		}
		if token != "" {
			q.Set("continuation_token", token)
		}
		var page listPage
		if err := c.getJSON(ctx, gateway.Request{Path: "/v1/sprites", Query: q, Timeout: opts.Timeout, Attempts: opts.Attempts}, &page); err != nil {
			return nil, err
		}
		out.Pages++
		out.Org = page.Name
		out.Sprites = append(out.Sprites, page.Sprites...)
		out.Running, out.Warm, out.Cold = page.Running, page.Warm, page.Cold
		out.RunningLimit, out.WarmLimit = page.RunningLimit, page.WarmLimit
		if !page.HasMore || opts.FirstPageOnly {
			return out, nil
		}
		next := page.NextContinuationToken
		if next == "" || seen[next] {
			return nil, fmt.Errorf("listing sprites: has_more is true but continuation token %q is empty or repeated", next)
		}
		if out.Pages >= maxListPages {
			return nil, fmt.Errorf("listing sprites: gave up after %d pages", out.Pages)
		}
		seen[next] = true
		token = next
	}
}

// Get returns one Sprite. A missing Sprite is a *gateway.Error with status 404.
func (c *Client) Get(ctx context.Context, name string) (*Sprite, error) {
	return c.get(ctx, name, 0, 0)
}

func (c *Client) get(ctx context.Context, name string, timeout time.Duration, attempts int) (*Sprite, error) {
	var s Sprite
	if err := c.getJSON(ctx, gateway.Request{Path: spritePath(name), Timeout: timeout, Attempts: attempts}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// IsNotFound reports whether err is the API's 404.
func IsNotFound(err error) bool {
	return gateway.StatusOf(err) == http.StatusNotFound
}

// CreateRequest is the body of POST /v1/sprites. Labels follow sprites-go
// (V-5); OpenAPI doesn't list the field.
type CreateRequest struct {
	Name        string              `json:"name"`
	URLSettings *URLSettingsRequest `json:"url_settings,omitempty"`
	Labels      []string            `json:"labels,omitempty"`
}

// Create makes a new Sprite. It is never retried: a retry after a lost
// response would hit "name taken" and hide whether the first call worked.
func (c *Client) Create(ctx context.Context, req CreateRequest) (*Sprite, error) {
	if req.Name == "" {
		return nil, errors.New("creating sprite: name is required")
	}
	resp, err := c.sendJSON(ctx, http.MethodPost, "/v1/sprites", req, 1)
	if err != nil {
		return nil, err
	}
	s := Sprite{Name: req.Name}
	if len(strings.TrimSpace(string(resp.Body))) > 0 {
		if err := json.Unmarshal(resp.Body, &s); err != nil {
			return nil, decodeErr("POST", "/v1/sprites", resp.Body, err)
		}
	}
	return &s, nil
}

// UpdateRequest changes URL settings and/or adds labels. Labels are the ones
// to add; Update always sends the existing set plus these, so the result is
// the same whether the API treats `labels` as a replacement or an addition.
type UpdateRequest struct {
	URLSettings *URLSettingsRequest
	Labels      []string
}

type updateBody struct {
	URLSettings *URLSettingsRequest `json:"url_settings,omitempty"`
	Labels      []string            `json:"labels,omitempty"`
	ClearLabels bool                `json:"clear_labels,omitempty"`
}

// Update sends PUT /v1/sprites/{name}. When labels are given it first reads
// the Sprite to build the full set, and fills url_settings from the current
// value if the caller didn't set one, because OpenAPI marks url_settings
// required on this call.
func (c *Client) Update(ctx context.Context, name string, req UpdateRequest) (*Sprite, error) {
	if req.URLSettings == nil && len(req.Labels) == 0 {
		return nil, errors.New("updating sprite: nothing to change")
	}
	body := updateBody{URLSettings: req.URLSettings}
	if len(req.Labels) > 0 {
		cur, err := c.Get(ctx, name)
		if err != nil {
			return nil, err
		}
		body.Labels = unionLabels(cur.Labels, req.Labels)
		if body.URLSettings == nil && cur.URLSettings != nil && cur.URLSettings.Auth != "" {
			body.URLSettings = &URLSettingsRequest{Auth: cur.URLSettings.Auth}
		}
	}
	resp, err := c.sendJSON(ctx, http.MethodPut, spritePath(name), body, 0)
	if err != nil {
		return nil, err
	}
	var s Sprite
	if len(strings.TrimSpace(string(resp.Body))) > 0 {
		if err := json.Unmarshal(resp.Body, &s); err != nil {
			return nil, decodeErr("PUT", spritePath(name), resp.Body, err)
		}
	}
	return &s, nil
}

// AddLabels adds labels to a Sprite, keeping the ones it has.
func (c *Client) AddLabels(ctx context.Context, name string, labels ...string) (*Sprite, error) {
	return c.Update(ctx, name, UpdateRequest{Labels: labels})
}

// RemoveLabels drops labels from a Sprite and keeps the rest. It sends the
// remaining set with clear_labels, the field sprites-go uses for
// `sprite config update --clear-labels` (V-5). Callers should re-read the
// Sprite: if the platform ignored clear_labels, the labels are still there.
func (c *Client) RemoveLabels(ctx context.Context, name string, remove ...string) (*Sprite, error) {
	cur, err := c.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	drop := map[string]bool{}
	for _, l := range remove {
		drop[l] = true
	}
	keep := []string{}
	for _, l := range cur.Labels {
		if !drop[l] {
			keep = append(keep, l)
		}
	}
	body := updateBody{Labels: keep, ClearLabels: true}
	if cur.URLSettings != nil && cur.URLSettings.Auth != "" {
		body.URLSettings = &URLSettingsRequest{Auth: cur.URLSettings.Auth}
	}
	resp, err := c.sendJSON(ctx, http.MethodPut, spritePath(name), body, 0)
	if err != nil {
		return nil, err
	}
	var s Sprite
	if len(strings.TrimSpace(string(resp.Body))) > 0 {
		if err := json.Unmarshal(resp.Body, &s); err != nil {
			return nil, decodeErr("PUT", spritePath(name), resp.Body, err)
		}
	}
	return &s, nil
}

// SetURLAuth sets the Sprite's URL auth mode.
func (c *Client) SetURLAuth(ctx context.Context, name, auth string) (*Sprite, error) {
	return c.Update(ctx, name, UpdateRequest{URLSettings: &URLSettingsRequest{Auth: auth}})
}

func unionLabels(existing, add []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range append(append([]string(nil), existing...), add...) {
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

// RefusedDeleteError is returned, before any network call, for a delete of a
// Sprite that isn't a rehearsal drill.
type RefusedDeleteError struct {
	Name string
}

func (e *RefusedDeleteError) Error() string {
	return fmt.Sprintf("refusing to delete sprite %q: Understudy only deletes its own %s* rehearsal sprites", e.Name, proto.DrillPrefix)
}

// DeleteDrill deletes a rehearsal Sprite. It is the only delete in this
// package. The platform can't restrict DELETE by method (V-19), so this
// check is the control that keeps Understudy from deleting a watched Sprite.
func (c *Client) DeleteDrill(ctx context.Context, name string) error {
	if !IsDrillName(name) {
		return &RefusedDeleteError{Name: name}
	}
	_, err := c.gw.Do(ctx, role, gateway.Request{Method: http.MethodDelete, Path: spritePath(name)})
	return err
}

// IsDrillName reports whether name is a rehearsal Sprite name Understudy may
// delete: the drill prefix followed by at least one character, made only of
// lowercase letters, digits and hyphens so the name can't smuggle a path.
func IsDrillName(name string) bool {
	rest, ok := strings.CutPrefix(name, proto.DrillPrefix)
	if !ok || rest == "" || len(name) > MaxNameLen {
		return false
	}
	for _, r := range name {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func spritePath(name string) string {
	return "/v1/sprites/" + url.PathEscape(name)
}

func (c *Client) getJSON(ctx context.Context, req gateway.Request, v any) error {
	resp, err := c.gw.Do(ctx, role, req)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(resp.Body, v); err != nil {
		return decodeErr(methodOr(req.Method), req.Path, resp.Body, err)
	}
	return nil
}

func (c *Client) sendJSON(ctx context.Context, method, path string, body any, attempts int) (*gateway.Response, error) {
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return c.gw.Do(ctx, role, gateway.Request{
		Method:   method,
		Path:     path,
		Header:   http.Header{"Content-Type": {"application/json"}},
		Body:     data,
		Attempts: attempts,
	})
}

func methodOr(m string) string {
	if m == "" {
		return http.MethodGet
	}
	return m
}

// DecodeError means a 2xx response body didn't have the documented shape.
// Body is kept so the board can show what actually came back.
type DecodeError struct {
	Method string
	Path   string
	Body   string
	Err    error
}

func (e *DecodeError) Error() string {
	body := e.Body
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	return fmt.Sprintf("sprites %s %s: unexpected response (%v): %s", e.Method, e.Path, e.Err, body)
}

func (e *DecodeError) Unwrap() error { return e.Err }

func decodeErr(method, path string, body []byte, err error) error {
	return &DecodeError{Method: method, Path: path, Body: string(body), Err: err}
}
