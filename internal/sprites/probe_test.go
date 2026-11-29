package sprites

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProbeExec(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		ok     bool
		errSub string
	}{
		{name: "raw empty body", status: 200, body: "", ok: true},
		{name: "framed exit 0", status: 200, body: "\x03\x00", ok: true},
		{name: "framed exit 1", status: 200, body: "\x02bad\x03\x01", errSub: "exit code 1: bad"},
		{name: "202 is not a pass", status: 202, body: "queued", errSub: "202 Accepted: queued"},
		{name: "server error retried never", status: 502, body: "upstream timeout", errSub: "502 Bad Gateway: upstream timeout"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.Join(r.URL.Query()["cmd"], " ") != "true" {
					t.Errorf("cmd %v", r.URL.Query()["cmd"])
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			r := c.ProbeExec(context.Background(), "mason")
			if r.Kind != ProbeExec || r.OK != tc.ok || r.Status != tc.status || calls.Load() != 1 {
				t.Fatalf("%+v after %d calls", r, calls.Load())
			}
			if tc.errSub != "" && !strings.Contains(r.Error, tc.errSub) {
				t.Fatalf("error %q, want %q", r.Error, tc.errSub)
			}
		})
	}
}

func TestProbeGetAndCheckpoints(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/sprites/mason":
			io.WriteString(w, `{"id":"sprite-1","name":"mason","status":"running"}`)
		case "/v1/sprites/mason/checkpoints":
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "no machine")
		}
	})
	g := c.ProbeGet(context.Background(), "mason")
	if !g.OK || g.Sprite.Status != StatusRunning || g.Status != 200 {
		t.Fatalf("get %+v", g)
	}
	cp := c.ProbeCheckpoints(context.Background(), "mason")
	if cp.OK || cp.Status != 503 || cp.Error != "503 Service Unavailable: no machine" {
		t.Fatalf("checkpoints %+v", cp)
	}
	if calls.Load() != 2 {
		t.Fatalf("probes retried: %d calls", calls.Load())
	}
}

func TestProbeTransportErrorIsVerbatim(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {})
	c.gw.Base = "http://127.0.0.1:1"
	c.gw.SpritesToken = "fake-token"
	r := c.ProbeGet(context.Background(), "mason")
	if r.OK || r.Status != 0 || !strings.Contains(r.Error, "connect") {
		t.Fatalf("%+v", r)
	}
}
