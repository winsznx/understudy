package tasks

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// socketPath keeps the path under the unix socket length limit (104 bytes
// on macOS), which a deep t.TempDir() can exceed.
func socketPath(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "api.sock")
	if len(p) < 100 {
		return p
	}
	dir, err := os.MkdirTemp("", "tsk")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return filepath.Join(dir, "api.sock")
}

type call struct {
	method, path, host string
	body               map[string]string
}

func newSocketServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) (*Client, func() []call) {
	t.Helper()
	sock := socketPath(t)
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var calls []call
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := call{method: r.Method, path: r.URL.Path, host: r.Host}
		b, _ := io.ReadAll(r.Body)
		if len(b) > 0 {
			json.Unmarshal(b, &c.body)
		}
		mu.Lock()
		calls = append(calls, c)
		mu.Unlock()
		h(w, r)
	}))
	srv.Listener.Close()
	srv.Listener = l
	srv.Start()
	t.Cleanup(srv.Close)
	return New(sock), func() []call {
		mu.Lock()
		defer mu.Unlock()
		return append([]call(nil), calls...)
	}
}

func TestHoldUpserts(t *testing.T) {
	c, calls := newSocketServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	if err := c.Hold(context.Background(), "watch", 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 1 || got[0].method != http.MethodPut || got[0].path != "/v1/tasks/watch" || got[0].host != "sprite" || got[0].body["expire"] != "2m" {
		t.Fatalf("%+v", got)
	}
}

func TestHoldFallsBackToPost(t *testing.T) {
	c, calls := newSocketServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
	})
	if err := c.Hold(context.Background(), "watch", 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	got := calls()
	if len(got) != 2 || got[1].method != http.MethodPost || got[1].path != "/v1/tasks" || got[1].body["name"] != "watch" || got[1].body["expire"] != "2m" {
		t.Fatalf("%+v", got)
	}
}

func TestHoldPostConflictRetriesPut(t *testing.T) {
	var puts int
	c, calls := newSocketServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPut:
			puts++
			if puts == 1 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(http.StatusOK)
		case http.MethodPost:
			w.WriteHeader(http.StatusConflict)
		}
	})
	if err := c.Hold(context.Background(), "watch", time.Minute); err != nil {
		t.Fatal(err)
	}
	if n := len(calls()); n != 3 {
		t.Fatalf("%d calls", n)
	}
}

func TestHoldKeepsErrorBody(t *testing.T) {
	c, _ := newSocketServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"invalid expire"}`)
	})
	err := c.Hold(context.Background(), "watch", 90*time.Second)
	ge, ok := err.(*gateway.Error)
	if !ok || ge.Status != 400 || ge.Body != `{"error":"invalid expire"}` || ge.Role != "tasks" {
		t.Fatalf("err %#v", err)
	}
}

func TestHoldValidatesExpire(t *testing.T) {
	c := New(socketPath(t))
	for _, d := range []time.Duration{0, -time.Second, 61 * time.Minute} {
		if err := c.Hold(context.Background(), "watch", d); err == nil {
			t.Errorf("expire %s accepted", d)
		}
	}
}

func TestReleaseAndList(t *testing.T) {
	c, calls := newSocketServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/tasks/watch":
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet:
			io.WriteString(w, `{"tasks":[{"name":"watch","started_at":"2026-11-29T10:00:00Z","expires_at":"2026-11-29T10:02:00Z"}]}`)
		}
	})
	ctx := context.Background()
	if err := c.Release(ctx, "watch"); err != nil {
		t.Fatal(err)
	}
	if err := c.Release(ctx, "gone"); err != nil {
		t.Fatalf("missing task: %v", err)
	}
	ts, err := c.List(ctx)
	if err != nil || len(ts) != 1 || ts[0].Name != "watch" || ts[0].ExpiresAt.Sub(ts[0].StartedAt) != 2*time.Minute {
		t.Fatalf("%+v %v", ts, err)
	}
	if n := len(calls()); n != 3 {
		t.Fatalf("%d calls", n)
	}
}

func TestSocketMissing(t *testing.T) {
	c := New(socketPath(t))
	err := c.Hold(context.Background(), "watch", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "api.sock") {
		t.Fatalf("err %v", err)
	}
}

func TestFormatExpire(t *testing.T) {
	for d, want := range map[time.Duration]string{
		2 * time.Minute:         "2m",
		time.Hour:               "1h",
		90 * time.Second:        "90s",
		1500 * time.Millisecond: "2s",
	} {
		if got := formatExpire(d); got != want {
			t.Errorf("%s: %s, want %s", d, got, want)
		}
	}
}
