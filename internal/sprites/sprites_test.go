package sprites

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
	dir.Set(gateway.Connection{Role: gateway.RoleSprites, BaseURL: srv.URL, Connected: true})
	gw := gateway.New(dir)
	gw.Sleep = func(context.Context, time.Duration) error { return nil }
	return New(gw), &calls
}

func TestListFollowsPages(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sprites" {
			t.Errorf("path %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("prefix") != "mas" || q.Get("max_results") != "2" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		switch q.Get("continuation_token") {
		case "":
			io.WriteString(w, `{"name":"acme","sprites":[{"id":"sprite-1","name":"mason","status":"running"},{"id":"sprite-2","name":"mason-2","status":"warm"}],"has_more":true,"next_continuation_token":"t1","running":1,"warm":1,"cold":0}`)
		case "t1":
			io.WriteString(w, `{"name":"acme","sprites":[{"id":"sprite-3","name":"mason-3","status":"cold","labels":["understudy-watched"]}],"has_more":false,"running":0,"warm":0,"cold":1,"running_limit":10,"warm_limit":20}`)
		default:
			t.Errorf("unexpected token %q", q.Get("continuation_token"))
		}
	})
	res, err := c.List(context.Background(), ListOptions{Prefix: "mas", MaxResults: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Sprites) != 3 || res.Pages != 2 || calls.Load() != 2 {
		t.Fatalf("got %d sprites over %d pages, %d calls", len(res.Sprites), res.Pages, calls.Load())
	}
	if res.Org != "acme" || res.RunningLimit != 10 || res.WarmLimit != 20 {
		t.Fatalf("result %+v", res)
	}
	if !res.Sprites[2].HasLabel("understudy-watched") || !res.Sprites[2].Asleep() {
		t.Fatalf("third sprite %+v", res.Sprites[2])
	}
}

func TestListRefusesRepeatedToken(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"sprites":[],"has_more":true,"next_continuation_token":"same"}`)
	})
	if _, err := c.List(context.Background(), ListOptions{}); err == nil || !strings.Contains(err.Error(), "repeated") {
		t.Fatalf("err = %v", err)
	}
}

func TestGetKeepsProviderError(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":"sprite not found"}`)
	})
	_, err := c.Get(context.Background(), "gone")
	if !IsNotFound(err) {
		t.Fatalf("err = %v", err)
	}
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Body != `{"error":"sprite not found"}` {
		t.Fatalf("body not kept: %v", err)
	}
}

func TestGetParsesNullableFields(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"sprite-01234567-89ab","name":"mason","organization":"acme","url":"https://mason.sprites.app","status":"unknown","created_at":"2026-01-15T10:30:00Z","updated_at":"2026-01-15T10:30:00Z","last_running_at":null,"version":null,"url_settings":{"auth":"public"}}`)
	})
	s, err := c.Get(context.Background(), "mason")
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != "unknown" || s.Asleep() || s.LastRunningAt != nil || s.URLSettings.Auth != AuthPublic {
		t.Fatalf("sprite %+v", s)
	}
}

func TestCreateSendsLabelsAndNeverRetries(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || body["name"] != "mason-understudy" {
			t.Errorf("%s %v", r.Method, body)
		}
		if labels, _ := body["labels"].([]any); len(labels) != 2 {
			t.Errorf("labels %v", body["labels"])
		}
		if us, _ := body["url_settings"].(map[string]any); us["auth"] != "sprite" {
			t.Errorf("url_settings %v", body["url_settings"])
		}
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := c.Create(context.Background(), CreateRequest{
		Name:        "mason-understudy",
		URLSettings: &URLSettingsRequest{Auth: AuthSprite},
		Labels:      []string{"understudy-standby", "understudy-box"},
	})
	if gateway.StatusOf(err) != http.StatusBadGateway || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}

func TestUpdateSendsUnionOfLabels(t *testing.T) {
	var put map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, `{"id":"sprite-1","name":"mason","labels":["dev","understudy-box"],"url_settings":{"auth":"sprite","private_access":"admins"}}`)
		case http.MethodPut:
			json.NewDecoder(r.Body).Decode(&put)
			io.WriteString(w, `{"id":"sprite-1","name":"mason"}`)
		}
	})
	if _, err := c.AddLabels(context.Background(), "mason", "understudy-watched", "understudy-box"); err != nil {
		t.Fatal(err)
	}
	labels, _ := put["labels"].([]any)
	got := []string{}
	for _, l := range labels {
		got = append(got, l.(string))
	}
	if strings.Join(got, ",") != "dev,understudy-box,understudy-watched" {
		t.Fatalf("labels sent %v", got)
	}
	us, _ := put["url_settings"].(map[string]any)
	if us["auth"] != "sprite" || us["private_access"] != nil {
		t.Fatalf("url_settings sent %v", put["url_settings"])
	}
}

func TestSetURLAuthSkipsLabelRead(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut {
			t.Errorf("unexpected %s", r.Method)
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != `{"url_settings":{"auth":"public"}}` {
			t.Errorf("body %s", b)
		}
		io.WriteString(w, `{}`)
	})
	if _, err := c.SetURLAuth(context.Background(), "mason", AuthPublic); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls", calls.Load())
	}
}

func TestDeleteRefusesNonDrillNames(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete || r.URL.Path != "/v1/sprites/understudy-drill-mason-202611281420" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, name := range []string{
		"mason",
		"mason-understudy",
		"understudy-keeper",
		"understudy-drill",
		"xunderstudy-drill-a",
		"understudy-drill-",
		"understudy-drill-../mason",
		"understudy-drill-Mason",
		"",
	} {
		err := c.DeleteDrill(context.Background(), name)
		var re *RefusedDeleteError
		if !errors.As(err, &re) || re.Name != name {
			t.Errorf("DeleteDrill(%q) = %v, want refusal", name, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("refused deletes reached the network: %d calls", calls.Load())
	}
	if err := c.DeleteDrill(context.Background(), "understudy-drill-mason-202611281420"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("%d calls", calls.Load())
	}
}

func TestServices(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sprites/mason/services":
			io.WriteString(w, `[{"name":"web","cmd":"python","args":["-m","http.server"],"needs":[],"http_port":8000,"state":{"name":"web","status":"running","pid":12}}]`)
		case r.Method == http.MethodPut && r.URL.Path == "/v1/sprites/mason/services/understudy":
			b, _ := io.ReadAll(r.Body)
			if string(b) != `{"cmd":"/home/sprite/.understudy/helper","args":[],"needs":[]}` {
				t.Errorf("put body %s", b)
			}
			io.WriteString(w, `{"name":"understudy","cmd":"/home/sprite/.understudy/helper","args":[],"needs":[],"state":{"name":"understudy","status":"starting"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sprites/mason/services/web/restart":
			io.WriteString(w, "{\"type\":\"started\",\"timestamp\":1}\n{\"type\":\"stdout\",\"data\":\"hi\\n\",\"timestamp\":2}\n{\"type\":\"complete\",\"log_files\":{\"stdout\":\"/.sprite/logs/services/web.log\"},\"timestamp\":3}\n")
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sprites/mason/services/web/start":
			io.WriteString(w, "{\"type\":\"started\",\"timestamp\":1}\n{\"type\":\"error\",\"data\":\"exec: python: not found\",\"timestamp\":2}\n")
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	svcs, err := c.ListServices(ctx, "mason")
	if err != nil || len(svcs) != 1 || *svcs[0].HTTPPort != 8000 || svcs[0].State.Status != "running" {
		t.Fatalf("list %+v %v", svcs, err)
	}
	s, err := c.PutService(ctx, "mason", "understudy", ServiceRequest{Cmd: "/home/sprite/.understudy/helper"})
	if err != nil || s.State.Status != "starting" {
		t.Fatalf("put %+v %v", s, err)
	}
	evs, err := c.RestartService(ctx, "mason", "web")
	if err != nil || len(evs) != 3 || evs[1].Data != "hi\n" || evs[2].LogFiles["stdout"] == "" {
		t.Fatalf("restart %+v %v", evs, err)
	}
	_, err = c.StartService(ctx, "mason", "web")
	var se *StreamError
	if !errors.As(err, &se) || se.Message != "exec: python: not found" || !strings.Contains(se.Op, "start web on mason") {
		t.Fatalf("start err %v", err)
	}
	if _, err := c.PutService(ctx, "mason", "x", ServiceRequest{}); err == nil {
		t.Fatal("PutService without cmd should fail")
	}
}

func TestCheckpointStream(t *testing.T) {
	cases := []struct {
		name, body, wantErr, wantComplete string
	}{
		{
			name:         "complete",
			body:         "{\"type\":\"info\",\"data\":\"Creating checkpoint...\",\"time\":\"2026-01-05T10:30:00Z\"}\n{\"type\":\"keepalive\",\"time\":\"2026-01-05T10:30:01Z\"}\n{\"type\":\"complete\",\"data\":\"Checkpoint v3 created successfully\",\"time\":\"2026-01-05T10:30:02Z\"}\n",
			wantComplete: "Checkpoint v3 created successfully",
		},
		{
			name:    "error event",
			body:    "{\"type\":\"info\",\"data\":\"Creating checkpoint...\"}\n{\"type\":\"error\",\"error\":\"Checkpoint failed: disk full\",\"code\":\"disk_full\"}\n",
			wantErr: "Checkpoint failed: disk full (disk_full)",
		},
		{
			name:    "truncated",
			body:    "{\"type\":\"info\",\"data\":\"Creating checkpoint...\"}\n",
			wantErr: "without a complete event",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.URL.Path != "/v1/sprites/mason/checkpoint" || string(b) != `{"comment":"understudy: last try"}` {
					t.Errorf("%s %s", r.URL.Path, b)
				}
				w.Header().Set("Content-Type", "application/x-ndjson")
				io.WriteString(w, tc.body)
			})
			res, err := c.CreateCheckpoint(context.Background(), "mason", "understudy: last try")
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil || res.Complete != tc.wantComplete || len(res.Info) != 1 || calls.Load() != 1 {
				t.Fatalf("res %+v err %v", res, err)
			}
		})
	}
}

func TestCheckpointServerErrorKeepsBody(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "machine unreachable")
	})
	_, err := c.CreateCheckpoint(context.Background(), "mason", "x")
	var ge *gateway.Error
	if !errors.As(err, &ge) || ge.Body != "machine unreachable" || calls.Load() != 1 {
		t.Fatalf("err %v after %d calls", err, calls.Load())
	}
}

func TestFS(t *testing.T) {
	c, calls := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch r.URL.Path {
		case "/v1/sprites/mason/fs/write":
			b, _ := io.ReadAll(r.Body)
			if r.Method != http.MethodPut || q.Get("path") != "/home/sprite/.understudy/helper" || q.Get("workingDir") != "/" || q.Get("mode") != "0755" || q.Get("mkdir") != "true" || string(b) != "ELF" {
				t.Errorf("write %s %s %q", r.Method, r.URL.RawQuery, b)
			}
			io.WriteString(w, `{"path":"/home/sprite/.understudy/helper","size":3,"mode":"0755"}`)
		case "/v1/sprites/mason/fs/read":
			if q.Get("path") != "/etc/os-release" || q.Get("workingDir") != "/" {
				t.Errorf("read %s", r.URL.RawQuery)
			}
			io.WriteString(w, "ID=ubuntu\n")
		}
	})
	ctx := context.Background()
	wr, err := c.WriteFile(ctx, "mason", "/home/sprite/.understudy/helper", []byte("ELF"), 0o755)
	if err != nil || wr.Size != 3 {
		t.Fatalf("write %+v %v", wr, err)
	}
	b, err := c.ReadFile(ctx, "mason", "/etc/os-release")
	if err != nil || string(b) != "ID=ubuntu\n" {
		t.Fatalf("read %q %v", b, err)
	}
	before := calls.Load()
	if _, err := c.WriteFile(ctx, "mason", "/big", make([]byte, MaxWriteFile+1), 0o644); err == nil || !strings.Contains(err.Error(), "16 MiB") {
		t.Fatalf("oversized write err = %v", err)
	}
	if calls.Load() != before {
		t.Fatal("oversized write reached the network")
	}
}

func TestPoliciesAndUsage(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/sprites/k/policy/network":
			io.WriteString(w, `{"rules":[{"action":"allow","domain":"github.com"}]}`)
		case "POST /v1/sprites/k/policy/network":
			if string(b) != `{"rules":[{"action":"allow","domain":"go.dev"}]}` {
				t.Errorf("network body %s", b)
			}
			io.WriteString(w, string(b))
		case "POST /v1/sprites/demo/policy/resources":
			if string(b) != `{"memory":{"limit_mb":512}}` {
				t.Errorf("resources body %s", b)
			}
		case "GET /v1/usage":
			if r.URL.Query().Get("start") != "2026-11-01T00:00:00Z" || r.URL.Query().Get("group_by") != "sprite" {
				t.Errorf("usage query %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"start":"2026-11-01T00:00:00Z","end":"2026-11-29T00:00:00Z","interval":null,"partial":false,"usage":[{"start":"2026-11-01T00:00:00Z","end":"2026-11-29T00:00:00Z","last_recorded_at":null,"cpu_time_sec":12.5,"reserved_memory_byte_sec":1e9,"sprite_ref":"default/mason"}]}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})
	ctx := context.Background()
	p, err := c.GetNetworkPolicy(ctx, "k")
	if err != nil || p.Rules[0].Domain != "github.com" {
		t.Fatalf("network %+v %v", p, err)
	}
	if err := c.SetNetworkPolicy(ctx, "k", NetworkPolicy{Rules: []NetworkRule{{Action: "allow", Domain: "go.dev"}}}); err != nil {
		t.Fatal(err)
	}
	if err := c.SetResourcesPolicy(ctx, "demo", ResourcesPolicy{Memory: &MemoryPolicy{LimitMB: 512}}); err != nil {
		t.Fatal(err)
	}
	u, err := c.Usage(ctx, UsageQuery{Start: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), GroupBy: "sprite"})
	if err != nil || len(u.Buckets) != 1 || u.Buckets[0].CPUTimeSec != 12.5 || u.Interval != nil {
		t.Fatalf("usage %+v %v", u, err)
	}
}

func TestRemoveLabelsSendsClearLabels(t *testing.T) {
	var got map[string]any
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			io.WriteString(w, `{"id":"sprite-1","name":"mason","organization":"o","url":"u","status":"running","created_at":"2026-11-28T00:00:00Z","updated_at":"2026-11-28T00:00:00Z","labels":["team","understudy-watched","understudy-box"],"url_settings":{"auth":"sprite"}}`)
		case http.MethodPut:
			_ = json.NewDecoder(r.Body).Decode(&got)
			io.WriteString(w, `{}`)
		}
	})
	if _, err := c.RemoveLabels(context.Background(), "mason", "understudy-watched"); err != nil {
		t.Fatal(err)
	}
	labels, _ := got["labels"].([]any)
	if got["clear_labels"] != true || len(labels) != 2 || labels[0] != "team" || labels[1] != "understudy-box" {
		t.Fatalf("body %v", got)
	}
}
