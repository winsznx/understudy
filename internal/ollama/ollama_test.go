package ollama

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

func newTestClient(t *testing.T, h http.HandlerFunc) (*Client, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	dir := gateway.NewDirectory(nil)
	dir.Set(gateway.Connection{Role: gateway.RoleOllama, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	return New(gw), &calls
}

func TestTags(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			t.Errorf("path %s", r.URL.Path)
		}
		io.WriteString(w, `{"models":[{"name":"gemma4:31b","model":"gemma4:31b"},{"model":"qwen3:32b"}]}`)
	})
	got, err := c.Tags(context.Background())
	if err != nil || strings.Join(got, ",") != "gemma4:31b,qwen3:32b" {
		t.Fatalf("%v %v", got, err)
	}
}

func TestDraftReport(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/api/chat" || req.Stream || req.Model != DefaultModel || len(req.Messages) != 2 {
			t.Errorf("%s %+v", r.URL.Path, req)
		}
		if req.Messages[0].Role != "system" || req.Messages[0].Content != SystemPrompt {
			t.Errorf("system message %+v", req.Messages[0])
		}
		if req.Messages[1].Role != "user" || req.Messages[1].Content != `{"seq":7,"sprite":"mason"}` {
			t.Errorf("user message %+v", req.Messages[1])
		}
		io.WriteString(w, `{"model":"gemma4:31b","message":{"role":"assistant","content":"mason froze at 14:02:11 UTC"},"done":true}`)
	})
	d, err := c.DraftReport(context.Background(), map[string]any{"sprite": "mason", "seq": 7})
	if err != nil || d.Content != "mason froze at 14:02:11 UTC" || d.Model != "gemma4:31b" {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestDraftReportRawJSON(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"message":{"content":"ok"}}`)
	})
	if _, err := c.DraftReport(context.Background(), json.RawMessage(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DraftReport(context.Background(), []byte(`{not json`)); err == nil {
		t.Fatal("invalid JSON accepted")
	}
}

func TestDraftReportErrors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		check  func(error) bool
	}{
		{"server error kept verbatim, no retry", 500, `{"error":"model overloaded"}`, func(err error) bool {
			var ge *gateway.Error
			return errors.As(err, &ge) && ge.Body == `{"error":"model overloaded"}`
		}},
		{"empty content", 200, `{"message":{"content":"  "}}`, func(err error) bool {
			var re *ResponseError
			return errors.As(err, &re) && strings.Contains(re.Reason, "empty")
		}},
		{"error field", 200, `{"error":"model not found"}`, func(err error) bool {
			var re *ResponseError
			return errors.As(err, &re) && re.Reason == "model not found"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			_, err := c.DraftReport(context.Background(), map[string]string{"x": "y"})
			if !tc.check(err) || calls.Load() != 1 {
				t.Fatalf("err %v after %d calls", err, calls.Load())
			}
		})
	}
}
