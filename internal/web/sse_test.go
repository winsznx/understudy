package web

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

// readEvent reads one SSE "update" event, skipping comments.
func readEvent(t *testing.T, r *bufio.Reader) view.Update {
	t.Helper()
	var event, data string
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatalf("read stream: %v", err)
		}
		line = strings.TrimRight(line, "\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data = strings.TrimPrefix(line, "data: ")
		case line == "" && event != "":
			if event != "update" {
				t.Fatalf("event %q", event)
			}
			var u view.Update
			if err := json.Unmarshal([]byte(data), &u); err != nil {
				t.Fatalf("decode %q: %v", data, err)
			}
			return u
		}
	}
}

func openStream(t *testing.T, srv *httptest.Server, path string, session bool) (*http.Response, *bufio.Reader) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if session {
		req.AddCookie(&http.Cookie{Name: "__Host-understudy", Value: testSession})
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream %s: %d", path, resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("content type %q", ct)
	}
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, ":") {
		t.Fatalf("first line %q: %v", line, err)
	}
	return resp, r
}

func TestSSEDeliversUpdates(t *testing.T) {
	h := newHarness(t)
	h.s.heartbeat = 20 * time.Millisecond
	srv := httptest.NewServer(h.s)
	// Registered before the stream, so the stream body closes first and
	// Close doesn't wait on a handler that is still streaming.
	t.Cleanup(srv.Close)

	_, r := openStream(t, srv, "/api/v1/events", true)

	card := makeCard("mason", view.StateSteppingIn)
	st := runningStepIn()
	start := time.Now()
	h.backend.ownerUpdates <- view.Update{Card: &card}
	u := readEvent(t, r)
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("update took %v, want under 2 s (F14 AC2)", elapsed)
	}
	if u.Card == nil || u.Card.Name != "mason" || u.Card.Status != card.Status {
		t.Fatalf("card update: %+v", u)
	}
	h.backend.ownerUpdates <- view.Update{StepIn: &st}
	if u := readEvent(t, r); u.StepIn == nil || u.StepIn.ID != 42 || len(u.StepIn.Steps) != 11 {
		t.Fatalf("step-in update: %+v", u)
	}
	entry := view.TimelineEntry{At: testNow, Plain: "Woke mason-understudy.", Kind: "stepin"}
	h.backend.ownerUpdates <- view.Update{Sprite: "mason", Timeline: &entry}
	if u := readEvent(t, r); u.Sprite != "mason" || u.Timeline == nil || u.Timeline.Plain != entry.Plain || !u.Timeline.At.Equal(testNow) {
		t.Fatalf("timeline update: %+v", u)
	}

	// Heartbeat comments keep proxies from closing an idle stream.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(line, ": ping") {
			return
		}
	}
	t.Fatal("no heartbeat comment")
}

func TestDemoSSELeaksNothing(t *testing.T) {
	h := newHarness(t)
	demo := makeCard("understudy-demo-1", view.StateSteppingIn)
	demo.Demo = true
	secret := makeCard("secret-sprite", view.StateAsking)
	h.backend.demo = view.Board{Cards: []view.Card{demo}}

	srv := httptest.NewServer(h.s)
	// Registered before the stream, so the stream body closes first and
	// Close doesn't wait on a handler that is still streaming.
	t.Cleanup(srv.Close)
	resp, _ := openStream(t, srv, "/api/v1/demo/events", false)

	secretStep := runningStepIn()
	secretStep.Old, secretStep.New = "secret-sprite", "secret-sprite-understudy"
	demoStep := runningStepIn()
	demoStep.Old, demoStep.New = "understudy-demo-1", "understudy-demo-1-understudy"
	demoUpdate := demo
	demoUpdate.Status = "understudy-demo-1 stopped answering. Moving you to understudy-demo-1-understudy."

	h.backend.demoUpdates <- view.Update{Card: &secret}
	h.backend.demoUpdates <- view.Update{StepIn: &secretStep}
	h.backend.demoUpdates <- view.Update{Board: &view.Board{Cards: []view.Card{demo, secret}, Banner: "secret-sprite banner", Error: "secret-sprite error"}}
	h.backend.demoUpdates <- view.Update{Card: &secret, StepIn: &secretStep}
	h.backend.demoUpdates <- view.Update{Card: &demoUpdate}
	h.backend.demoUpdates <- view.Update{StepIn: &demoStep}
	h.backend.demoUpdates <- view.Update{Sprite: "understudy-demo-1", Timeline: &view.TimelineEntry{At: testNow, Plain: "owner-only timeline line"}}
	close(h.backend.demoUpdates)

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	out := string(body)
	if strings.Contains(out, "secret-sprite") || strings.Contains(out, "owner-only timeline line") {
		t.Fatalf("demo stream leaked a non-demo Sprite: %s", out)
	}
	if n := strings.Count(out, "event: update"); n != 3 {
		t.Fatalf("demo stream sent %d updates, want 3 (board, demo card, demo step-in): %s", n, out)
	}
	for _, s := range []string{demoUpdate.Status, `"old":"understudy-demo-1"`} {
		if !strings.Contains(out, s) {
			t.Fatalf("demo stream missing %q: %s", s, out)
		}
	}
	if strings.Contains(out, `"can_step_in":true`) || strings.Contains(out, `"incident_id"`) {
		t.Fatalf("demo stream carries actions: %s", out)
	}
}
