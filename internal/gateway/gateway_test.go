package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func testClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := NewDirectory(nil)
	dir.Set(Connection{Role: RoleBox, Provider: "box", ID: "conn_1", BaseURL: srv.URL + "/v1/gateway/box/conn_1", Connected: true})
	c := New(dir)
	c.Sleep = func(context.Context, time.Duration) error { return nil }
	return c, &calls
}

func TestDoRetriesServerErrors(t *testing.T) {
	var n atomic.Int32
	c, calls := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		io.WriteString(w, "ok")
	})
	resp, err := c.Do(context.Background(), RoleBox, Request{Path: "/users/me"})
	if err != nil {
		t.Fatal(err)
	}
	if string(resp.Body) != "ok" || calls.Load() != 3 {
		t.Fatalf("body %q after %d calls", resp.Body, calls.Load())
	}
}

func TestDoNeverRetries4xx(t *testing.T) {
	c, calls := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"message":"bad key"}`)
	})
	_, err := c.Do(context.Background(), RoleBox, Request{Path: "/users/me"})
	if StatusOf(err) != http.StatusUnauthorized {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("4xx retried: %d calls", calls.Load())
	}
	ge := err.(*Error)
	if ge.Plain() != `401 Unauthorized: {"message":"bad key"}` {
		t.Fatalf("Plain() = %q", ge.Plain())
	}
}

func TestDoStopsAfterAttempts(t *testing.T) {
	c, calls := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := c.Do(context.Background(), RoleBox, Request{Path: "/x", Attempts: 3})
	if StatusOf(err) != http.StatusBadGateway || calls.Load() != 3 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}

func TestDoReplaysBody(t *testing.T) {
	var n atomic.Int32
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if string(b) != "payload" {
			t.Errorf("attempt %d got body %q", n.Load()+1, b)
		}
		if n.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	if _, err := c.Do(context.Background(), RoleBox, Request{Method: "POST", Path: "/x", Body: []byte("payload")}); err != nil {
		t.Fatal(err)
	}
}

func TestNotConnected(t *testing.T) {
	c := New(NewDirectory(nil))
	_, err := c.Do(context.Background(), RoleOllama, Request{Path: "/api/tags"})
	if _, ok := err.(*NotConnectedError); !ok {
		t.Fatalf("err = %T %v", err, err)
	}
}

func TestDirectSpritesToken(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok" || r.URL.Path != "/v1/sprites" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		io.WriteString(w, "{}")
	}))
	defer srv.Close()
	c := New(NewDirectory(nil))
	c.Base = srv.URL
	c.SpritesToken = "tok"
	if _, err := c.Do(context.Background(), RoleSprites, Request{Path: "/v1/sprites"}); err != nil {
		t.Fatal(err)
	}
}

func TestStreamKeepsBodyOpen(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "streamed")
	})
	resp, err := c.Do(context.Background(), RoleBox, Request{Path: "/x", Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Raw.Body.Close()
	b, _ := io.ReadAll(resp.Raw.Body)
	if string(b) != "streamed" {
		t.Fatalf("got %q", b)
	}
}

func TestTimeout(t *testing.T) {
	c, _ := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	_, err := c.Do(context.Background(), RoleBox, Request{Path: "/slow", Timeout: 50 * time.Millisecond, Attempts: 1})
	if err == nil || err.(*Error).Plain() != "timed out after 50ms" {
		t.Fatalf("err = %v", err)
	}
}
