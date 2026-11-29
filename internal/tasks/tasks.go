// Package tasks holds the keeper awake with the Sprite Tasks API. The API
// lives on the management socket inside the keeper's own Sprite, so these
// calls never go through the connector gateway.
package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// DefaultSocket is the Sprite management socket.
const DefaultSocket = "/.sprite/api.sock"

// MaxExpire is the API's longest hold per task.
const MaxExpire = time.Hour

// errRole tags errors from this package so the board can show them the same
// way as gateway errors.
const errRole gateway.Role = "tasks"

const callTimeout = 5 * time.Second

// Client talks to the Tasks API.
type Client struct {
	// SocketPath is the unix socket; tests point it elsewhere.
	SocketPath string
	http       *http.Client
}

// New returns a client for socketPath, or DefaultSocket if empty.
func New(socketPath string) *Client {
	if socketPath == "" {
		socketPath = DefaultSocket
	}
	c := &Client{SocketPath: socketPath}
	c.http = &http.Client{
		Timeout: callTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", c.SocketPath)
			},
		},
	}
	return c
}

// Task is one live hold.
type Task struct {
	Name      string    `json:"name"`
	StartedAt time.Time `json:"started_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Hold creates or refreshes task name so the Sprite stays running for
// expire. It sends the documented upsert (PUT /v1/tasks/{name}); whether
// PUT creates a missing task is unverified (V-20), so a 404 falls back to
// POST /v1/tasks, and a 409 from that (another holder won the race) is
// followed by one more PUT.
func (c *Client) Hold(ctx context.Context, name string, expire time.Duration) error {
	if name == "" {
		return errors.New("tasks: name is required")
	}
	if expire <= 0 || expire > MaxExpire {
		return fmt.Errorf("tasks: expire %s must be between 1s and %s", expire, MaxExpire)
	}
	exp := formatExpire(expire)
	putPath := "/v1/tasks/" + url.PathEscape(name)
	err := c.do(ctx, http.MethodPut, putPath, map[string]string{"expire": exp}, nil)
	if gateway.StatusOf(err) != http.StatusNotFound {
		return err
	}
	err = c.do(ctx, http.MethodPost, "/v1/tasks", map[string]string{"name": name, "expire": exp}, nil)
	if gateway.StatusOf(err) == http.StatusConflict {
		return c.do(ctx, http.MethodPut, putPath, map[string]string{"expire": exp}, nil)
	}
	return err
}

// Release deletes task name. A task that already expired is not an error.
func (c *Client) Release(ctx context.Context, name string) error {
	err := c.do(ctx, http.MethodDelete, "/v1/tasks/"+url.PathEscape(name), nil, nil)
	if gateway.StatusOf(err) == http.StatusNotFound {
		return nil
	}
	return err
}

// List returns the live tasks.
func (c *Client) List(ctx context.Context) ([]Task, error) {
	var out struct {
		Tasks []Task `json:"tasks"`
	}
	if err := c.do(ctx, http.MethodGet, "/v1/tasks", nil, &out); err != nil {
		return nil, err
	}
	return out.Tasks, nil
}

// formatExpire renders the shortest duration string the docs show
// ("30m", "1h") rather than Go's "30m0s".
func formatExpire(d time.Duration) string {
	switch {
	case d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	default:
		return fmt.Sprintf("%ds", (d+time.Second-1)/time.Second)
	}
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	// The host is the API's virtual host; the dialer ignores it and uses
	// the socket.
	req, err := http.NewRequestWithContext(ctx, method, "http://sprite"+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &gateway.Error{Role: errRole, Method: method, Path: path, Err: err}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return &gateway.Error{Role: errRole, Method: method, Path: path, Status: resp.StatusCode, Err: err}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &gateway.Error{Role: errRole, Method: method, Path: path, Status: resp.StatusCode, Body: string(data)}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("tasks %s %s: unexpected response (%v): %s", method, path, err, data)
		}
	}
	return nil
}
