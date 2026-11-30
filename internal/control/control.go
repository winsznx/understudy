// Package control is the keeper's local control socket. The `understudy`
// CLI on the keeper Sprite uses it to run watches and step-ins inside the
// keeper process, so background work outlives the CLI. Access is limited by
// the socket file's mode (0600, keeper's user only), which is why it needs
// no session or CSRF token.
package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

// SocketName is the socket's file name inside the data dir.
const SocketName = "keeper.sock"

// Backend is what the socket exposes.
type Backend interface {
	Board(ctx context.Context) (view.Board, error)
	Watch(ctx context.Context, req view.WatchRequest) error
	StepInNow(ctx context.Context, name, confirm string) (int64, error)
	StepInView(ctx context.Context, id int64) (view.StepIn, error)
	LoginURL(ctx context.Context) (string, error)
	UpdateSettings(ctx context.Context, u view.SettingsUpdate) error
	SimulateFreeze(ctx context.Context, name, confirm string) error
}

type errorBody struct {
	Error string `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError
	var ue *view.UserError
	if errors.As(err, &ue) && ue.Status != 0 {
		status = ue.Status
	}
	writeJSON(w, status, errorBody{Error: err.Error()})
}

// Handler serves the control API.
func Handler(b Backend) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		board, err := b.Board(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, board)
	})
	mux.HandleFunc("POST /login", func(w http.ResponseWriter, r *http.Request) {
		u, err := b.LoginURL(r.Context())
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"url": u})
	})
	mux.HandleFunc("PATCH /settings", func(w http.ResponseWriter, r *http.Request) {
		var u view.SettingsUpdate
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&u); err != nil {
			fail(w, &view.UserError{Status: 400, Message: "bad request"})
			return
		}
		if err := b.UpdateSettings(r.Context(), u); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"ok": "saved"})
	})
	mux.HandleFunc("POST /simulate-freeze", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Name, Confirm string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			fail(w, &view.UserError{Status: 400, Message: "bad request"})
			return
		}
		if err := b.SimulateFreeze(r.Context(), req.Name, req.Confirm); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"ok": "simulating"})
	})
	mux.HandleFunc("POST /watch", func(w http.ResponseWriter, r *http.Request) {
		var req view.WatchRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			fail(w, &view.UserError{Status: 400, Message: "bad request"})
			return
		}
		if err := b.Watch(r.Context(), req); err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]string{"ok": "watching"})
	})
	mux.HandleFunc("POST /step-in", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Name, Confirm string }
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
			fail(w, &view.UserError{Status: 400, Message: "bad request"})
			return
		}
		id, err := b.StepInNow(r.Context(), req.Name, req.Confirm)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusAccepted, map[string]int64{"id": id})
	})
	mux.HandleFunc("GET /step-ins/{id}", func(w http.ResponseWriter, r *http.Request) {
		var id int64
		if _, err := fmt.Sscan(r.PathValue("id"), &id); err != nil {
			fail(w, &view.UserError{Status: 400, Message: "bad id"})
			return
		}
		si, err := b.StepInView(r.Context(), id)
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, si)
	})
	return mux
}

// Listen opens the socket at dir/keeper.sock with mode 0600.
func Listen(dir string) (net.Listener, error) {
	path := filepath.Join(dir, SocketName)
	_ = os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// Client calls the control socket.
type Client struct {
	http *http.Client
}

// Dial returns a client for the socket in dir.
func Dial(dir string) *Client {
	path := filepath.Join(dir, SocketName)
	return &Client{http: &http.Client{
		Timeout: 10 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}},
	}}
}

// ErrKeeperDown means the keeper service isn't running.
var ErrKeeperDown = errors.New("the keeper service isn't running; start it with `sprite-env services start keeper`")

// Do sends one request and decodes the JSON reply into out.
func (c *Client) Do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://keeper"+path, body)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		var ne *net.OpError
		if errors.As(err, &ne) {
			return ErrKeeperDown
		}
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var eb errorBody
		if json.Unmarshal(data, &eb) == nil && eb.Error != "" {
			return errors.New(eb.Error)
		}
		return fmt.Errorf("keeper answered %d", resp.StatusCode)
	}
	if out != nil {
		return json.Unmarshal(data, out)
	}
	return nil
}
