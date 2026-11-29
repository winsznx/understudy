package jev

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
	"github.com/winsznx/understudy/internal/proto"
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
	dir.Set(gateway.Connection{Role: gateway.RoleTypeSafe, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	return New(gw), &calls
}

const wantBody = `{"model":"jev-latest","state":"S","questions":{"condition":{"type":"choice","instructions":"What is the condition of this Fly.io Sprite right now?","criteria":{"frozen":"The Sprite reports running but has stopped answering: heartbeats stopped or disk writes stopped completing, and exec probes through the API failed or timed out.","busy":"The Sprite is slow because of heavy CPU, memory or disk work, but at least some heartbeats, writes or exec probes still complete.","asleep":"The Sprite paused or stopped normally; the API reports warm or cold and nothing failed.","platform_trouble":"The Sprites API or network is failing for several Sprites at once, not just this one."}}}}`

func TestRequestBodyIsExact(t *testing.T) {
	b, err := RequestBody("", "S")
	if err != nil || string(b) != wantBody {
		t.Fatalf("%s %v", b, err)
	}
}

func TestClassify(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPost || r.URL.Path != "/v1/systemone" || string(b) != wantBody {
			t.Errorf("%s %s %s", r.Method, r.URL.Path, b)
		}
		io.WriteString(w, `{"model":"jev-1.13.0","answers":{"condition":{"choice":"frozen","probabilities":{"frozen":0.93,"busy":0.06,"asleep":0,"platform_trouble":0.01},"confidence":0.91}}}`)
	})
	a, err := c.Classify(context.Background(), "S")
	if err != nil {
		t.Fatal(err)
	}
	if a.Choice != Frozen || a.P(Frozen) != 0.93 || a.Confidence != 0.91 || a.Model != "jev-1.13.0" || a.Latency <= 0 {
		t.Fatalf("%+v", a)
	}
	if got := a.Summary(); got != "Jev: frozen 93% · busy 6% · asleep 0% · platform 1%" {
		t.Fatalf("summary %q", got)
	}
}

func TestClassifyNeverRetries(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, "overloaded")
	})
	_, err := c.Classify(context.Background(), "S")
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Body != "overloaded" || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}

func TestClassifyTimesOutAtFiveSeconds(t *testing.T) {
	if testing.Short() {
		t.Skip("waits for the 5 s timeout")
	}
	release := make(chan struct{})
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	start := time.Now()
	_, err := c.Classify(context.Background(), "S")
	if err == nil || !strings.Contains(err.Error(), "timed out after 5s") {
		t.Fatalf("err %v", err)
	}
	if d := time.Since(start); d > 7*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestParseAnswerRejectsUnknownChoice(t *testing.T) {
	_, err := ParseAnswer([]byte(`{"model":"jev-1","answers":{"condition":{"choice":"melting"}}}`))
	var re *ResponseError
	if !errors.As(err, &re) || !strings.Contains(re.Body, "melting") {
		t.Fatalf("err %v", err)
	}
}

func TestParseAnswerConfidenceForms(t *testing.T) {
	a, err := ParseAnswer([]byte(`{"answers":{"condition":{"choice":"busy","confidence":"0.7"}}}`))
	if err != nil || a.Confidence != 0.7 || a.Probabilities == nil {
		t.Fatalf("%+v %v", a, err)
	}
	a, err = ParseAnswer([]byte(`{"answers":{"condition":{"choice":"busy","confidence":"high"}}}`))
	if err != nil || a.ConfidenceLabel != "high" || a.Confidence != 0 {
		t.Fatalf("%+v %v", a, err)
	}
}

func TestModels(t *testing.T) {
	for body, want := range map[string]string{
		`{"data":[{"id":"jev-1.13.0"},{"id":"jev-latest"}]}`: "jev-1.13.0,jev-latest",
		`{"models":["jev-1.13.0"]}`:                          "jev-1.13.0",
		`[{"name":"jev-1.12.0"}]`:                            "jev-1.12.0",
	} {
		c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != ModelsPath {
				t.Errorf("path %s", r.URL.Path)
			}
			io.WriteString(w, body)
		})
		got, err := c.Models(context.Background())
		if err != nil || strings.Join(got, ",") != want {
			t.Errorf("%s: %v %v", body, got, err)
		}
	}
}

func TestBuildState(t *testing.T) {
	now := time.Date(2026, 11, 28, 14, 2, 30, 0, time.UTC)
	last := now.Add(-40 * time.Second)
	running := now.Add(-time.Hour)
	stalled := proto.AlarmWritesStalled
	var hbs []proto.Heartbeat
	for i := 0; i < 8; i++ {
		hbs = append(hbs, proto.Heartbeat{
			Seq:            int64(i),
			SentAt:         now.Add(time.Duration(i-8) * 10 * time.Second),
			MemAvailableKB: 100,
			MemTotalKB:     1000,
			Load1:          float64(i),
			WriteProbe:     proto.WriteProbe{LastMs: 4, PendingMs: int64(i) * 1000},
		})
	}
	hbs[7].Alarm = &stalled
	s, err := BuildState(State{
		Now:           now,
		APIStatus:     "running",
		LastRunningAt: &running,
		LastHeartbeat: &last,
		Heartbeats:    hbs,
		Probes: []Probe{
			{Kind: "exec", OK: false, At: now.Add(-5 * time.Second), Elapsed: 20 * time.Second, Error: "timed out after 20s"},
			{Kind: "get", OK: true, At: now.Add(-5 * time.Second), Elapsed: 180 * time.Millisecond, Status: 200},
		},
		KeeperListOK: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(s), &doc); err != nil {
		t.Fatalf("state isn't JSON: %v\n%s", err, s)
	}
	if doc["api_status"] != "running" || doc["heartbeat_age_s"].(float64) != 40 || doc["last_running_at"] != "2026-11-28T13:02:30Z" {
		t.Fatalf("%s", s)
	}
	beats := doc["last_heartbeats"].([]any)
	if len(beats) != 6 || beats[5].(map[string]any)["load1"].(float64) != 7 || beats[5].(map[string]any)["mem_available_pct"].(float64) != 10 {
		t.Fatalf("heartbeats %v", beats)
	}
	probes := doc["probes"].([]any)
	if p := probes[0].(map[string]any); p["error"] != "timed out after 20s" || p["elapsed_ms"].(float64) != 20000 {
		t.Fatalf("probe %v", p)
	}
	for _, want := range []string{"40 s ago", "1 of 2 probes failed", `alarm \"writes_stalled\"`, "pending for 7000 ms", "list-Sprites call succeeded"} {
		if !strings.Contains(s, want) {
			t.Errorf("state missing %q:\n%s", want, s)
		}
	}
}

func TestBuildStateNoHeartbeat(t *testing.T) {
	s, err := BuildState(State{Now: time.Now(), KeeperListOK: false, KeeperListError: "502 Bad Gateway"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"heartbeat_age_s":null`, "No heartbeat has ever arrived", `"api_status":"unknown"`, "502 Bad Gateway", "call failed"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q: %s", want, s)
		}
	}
}
