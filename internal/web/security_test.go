package web

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/view"
)

const wantCSP = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	h := newHarness(t)
	h.backend.board = view.Board{Cards: []view.Card{makeCard("mason", view.StateProtectedAwake)}}
	cases := []struct {
		method, path string
		opts         []reqOpt
	}{
		{"GET", "/", nil},
		{"GET", "/", owner()},
		{"GET", "/demo", nil},
		{"GET", "/healthz", nil},
		{"GET", "/static/app.css", nil},
		{"GET", "/static/", nil},
		{"GET", "/no/such/page", nil},
		{"GET", "/auth/login", nil},
		{"GET", "/auth/login?t=nope", nil},
		{"GET", "/api/v1/sprites", nil},
		{"GET", "/api/v1/sprites", owner()},
		{"POST", "/api/v1/sprites", []reqOpt{withSession()}},
		{"PUT", "/healthz", nil},
		{"POST", "/api/v1/heartbeat", nil},
		{"GET", "/api/v1/unknown", owner()},
	}
	want := map[string]string{
		"Content-Security-Policy":   wantCSP,
		"Strict-Transport-Security": "max-age=31536000",
		"X-Content-Type-Options":    "nosniff",
		"Referrer-Policy":           "no-referrer",
		"Permissions-Policy":        "()",
	}
	for _, c := range cases {
		w := h.do(c.method, c.path, nil, c.opts...)
		for k, v := range want {
			if got := w.Header().Get(k); got != v {
				t.Errorf("%s %s (%d): %s = %q, want %q", c.method, c.path, w.Code, k, got, v)
			}
		}
	}
}

// ownerAPIRoutes is every /api/ route that needs a session (PRD 16.1).
var ownerAPIRoutes = []struct{ method, path string }{
	{"GET", "/api/v1/events"},
	{"GET", "/api/v1/sprites"},
	{"GET", "/api/v1/org-sprites"},
	{"POST", "/api/v1/sprites"},
	{"PATCH", "/api/v1/sprites/mason"},
	{"DELETE", "/api/v1/sprites/mason"},
	{"POST", "/api/v1/sprites/mason/step-in"},
	{"POST", "/api/v1/sprites/mason/keep-waiting"},
	{"POST", "/api/v1/sprites/mason/rehearsals"},
	{"GET", "/api/v1/stepins/42"},
	{"GET", "/api/v1/reports/5"},
	{"POST", "/api/v1/reports/5/post"},
	{"GET", "/api/v1/setup"},
	{"POST", "/api/v1/notifications/test"},
	{"PATCH", "/api/v1/settings"},
	{"GET", "/api/v1/anything-else"},
}

func TestOwnerAPIRequiresSession(t *testing.T) {
	h := newHarness(t)
	h.backend.board = view.Board{Cards: []view.Card{makeCard("secret-sprite", view.StateProtectedAwake)}}
	h.backend.org = []view.OrgSprite{{Name: "secret-sprite"}}
	stale := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "__Host-understudy", Value: "not-a-session"}) }
	for _, rt := range ownerAPIRoutes {
		for _, opts := range [][]reqOpt{nil, {stale}, {stale, withCSRF(testCSRF)}} {
			w := h.do(rt.method, rt.path, jsonBody(`{"name":"mason","save_interval_s":30}`), opts...)
			if w.Code != http.StatusUnauthorized {
				t.Errorf("%s %s: status %d, want 401", rt.method, rt.path, w.Code)
				continue
			}
			var body map[string]map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Errorf("%s %s: body %q: %v", rt.method, rt.path, w.Body.String(), err)
				continue
			}
			if len(body) != 1 || body["error"]["code"] != "unauthorized" || body["error"]["message"] == "" {
				t.Errorf("%s %s: body %q", rt.method, rt.path, w.Body.String())
			}
			if strings.Contains(w.Body.String(), "secret-sprite") {
				t.Errorf("%s %s leaked data: %q", rt.method, rt.path, w.Body.String())
			}
		}
	}
	if len(h.backend.watched) != 0 || len(h.backend.stopped) != 0 || len(h.backend.stepInBy) != 0 {
		t.Fatalf("backend changed without a session: %+v", h.backend)
	}
}

func TestOwnerPagesRequireSession(t *testing.T) {
	h := newHarness(t)
	h.backend.board = view.Board{Cards: []view.Card{makeCard("secret-sprite", view.StateProtectedAwake)}}
	for _, p := range []string{"/sprites/secret-sprite", "/incidents/1", "/rehearsals/1", "/setup", "/settings"} {
		w := h.get(p)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("GET %s: status %d, want 401", p, w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, esc("You've been signed out.")) {
			t.Errorf("GET %s: no signed-out text in %q", p, body)
		}
		if strings.Contains(body, "secret-sprite") || strings.Contains(body, "csrf-token") {
			t.Errorf("GET %s leaked owner data", p)
		}
	}
}

// TestLandingForSignedOutVisitors covers "/" without a session: the public
// landing page, which shows demo Sprites at most and no owner data.
func TestLandingForSignedOutVisitors(t *testing.T) {
	h := newHarness(t)
	h.backend.board = view.Board{Cards: []view.Card{makeCard("secret-sprite", view.StateProtectedAwake)}}
	demo := makeCard("understudy-demo-1", view.StateProtectedAwake)
	demo.Demo = true
	h.backend.demo = view.Board{Cards: []view.Card{demo, makeCard("other-secret", view.StateAsking)}}
	for _, p := range []string{"/", "/about"} {
		w := h.get(p)
		if w.Code != http.StatusOK {
			t.Errorf("GET %s: status %d, want 200", p, w.Code)
		}
		body := w.Body.String()
		checkPage(t, p, body)
		for _, s := range []string{esc("When your Sprite freezes, your work moves to a standby."), `href="/demo"`, "understudy-demo-1"} {
			if !strings.Contains(body, s) {
				t.Errorf("GET %s: missing %q", p, s)
			}
		}
		for _, s := range []string{"secret-sprite", "other-secret", "csrf-token", "data-action="} {
			if strings.Contains(body, s) {
				t.Errorf("GET %s: contains %q", p, s)
			}
		}
	}
	if w := h.get("/", withSession()); !strings.Contains(w.Body.String(), "secret-sprite") {
		t.Errorf("GET / with a session should be the board")
	}
	if w := h.get("/about", withSession()); !strings.Contains(w.Body.String(), "Your Sprites") || strings.Contains(w.Body.String(), "secret-sprite") {
		t.Errorf("GET /about with a session should be the landing page with a link to the board")
	}
}

func TestCSRFRequiredOnStateChanges(t *testing.T) {
	h := newHarness(t)
	h.backend.postURL = "https://community.fly.io/t/1"
	for _, rt := range ownerAPIRoutes {
		if rt.method == "GET" {
			continue
		}
		for name, opts := range map[string][]reqOpt{
			"missing":  {withSession()},
			"mismatch": {withSession(), withCSRF("csrf-token-other")},
		} {
			w := h.do(rt.method, rt.path, jsonBody(`{}`), opts...)
			if w.Code != http.StatusForbidden {
				t.Errorf("%s %s with %s CSRF: status %d, want 403", rt.method, rt.path, name, w.Code)
			}
		}
	}
	w := h.do("POST", "/auth/logout", nil, withSession())
	if w.Code != http.StatusForbidden {
		t.Errorf("logout without CSRF: status %d, want 403", w.Code)
	}
	if len(h.backend.watched)+len(h.backend.stopped)+len(h.backend.stepInBy)+len(h.backend.updated) != 0 {
		t.Fatal("backend changed without a CSRF token")
	}

	w = h.do("POST", "/api/v1/sprites/mason/keep-waiting", nil, owner()...)
	if w.Code != http.StatusOK {
		t.Fatalf("keep-waiting with CSRF: status %d, body %s", w.Code, w.Body)
	}
}

func TestLogin(t *testing.T) {
	h := newHarness(t)
	h.auth.links["good"] = linkFresh
	h.auth.links["second"] = linkFresh
	h.auth.links["old"] = linkExpired

	w := h.get("/auth/login?t=good")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/" {
		t.Fatalf("fresh link: %d %q", w.Code, w.Header().Get("Location"))
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("cookies: %v", cookies)
	}
	c := cookies[0]
	if c.Name != "__Host-understudy" || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.MaxAge != 12*3600 {
		t.Fatalf("cookie flags: %+v", c)
	}
	if raw := w.Header().Get("Set-Cookie"); !strings.Contains(raw, "HttpOnly") || !strings.Contains(raw, "Secure") || !strings.Contains(raw, "SameSite=Strict") {
		t.Fatalf("Set-Cookie: %q", raw)
	}

	w = h.get("/auth/login?t=good")
	if w.Code != http.StatusGone || !strings.Contains(w.Body.String(), "That sign-in link was already used.") {
		t.Fatalf("reused link: %d %s", w.Code, w.Body)
	}
	if len(w.Result().Cookies()) != 0 {
		t.Fatal("reused link set a cookie")
	}

	w = h.get("/auth/login?t=old")
	body := w.Body.String()
	if w.Code != http.StatusGone || !strings.Contains(body, "That sign-in link has expired.") || !strings.Contains(body, "sprite exec -s understudy-keeper -- understudy login") {
		t.Fatalf("expired link: %d %s", w.Code, body)
	}

	w = h.get("/auth/login")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Links work once and expire after 10 minutes.") {
		t.Fatalf("no token: %d %s", w.Code, w.Body)
	}

	h.backend.setup.Rows[1].State = view.ConnMissing
	w = h.get("/auth/login?t=second")
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/setup" {
		t.Fatalf("missing connector: %d %q", w.Code, w.Header().Get("Location"))
	}

	if logs := h.logs.String(); strings.Contains(logs, "good") || strings.Contains(logs, "second") || strings.Contains(logs, "redeemed-session") {
		t.Fatalf("sign-in token or session in logs: %s", logs)
	}
}

func TestSessionSlides(t *testing.T) {
	h := newHarness(t)
	w := h.get("/api/v1/setup", withSession())
	if w.Code != http.StatusOK {
		t.Fatalf("status %d", w.Code)
	}
	c := w.Result().Cookies()
	if len(c) != 1 || c[0].Value != testSession || c[0].MaxAge != 12*3600 {
		t.Fatalf("session cookie not refreshed: %v", c)
	}
}

func TestLogout(t *testing.T) {
	h := newHarness(t)
	w := h.do("POST", "/auth/logout", nil, owner()...)
	if w.Code != http.StatusOK {
		t.Fatalf("logout: %d %s", w.Code, w.Body)
	}
	cs := w.Result().Cookies()
	if last := cs[len(cs)-1]; last.MaxAge >= 0 {
		t.Fatalf("cookie not cleared: %+v", last)
	}
	if w := h.get("/api/v1/sprites", withSession()); w.Code != http.StatusUnauthorized {
		t.Fatalf("session still valid after logout: %d", w.Code)
	}
}

func TestAuthRateLimit(t *testing.T) {
	h := newHarness(t)
	ip := withHeader("Fly-Client-IP", "203.0.113.7")
	for i := 0; i < 10; i++ {
		if w := h.get("/auth/login", ip); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	w := h.get("/auth/login", ip)
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") == "" {
		t.Fatalf("11th request: %d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
	if w := h.get("/auth/login", withHeader("Fly-Client-IP", "203.0.113.8")); w.Code != http.StatusOK {
		t.Fatalf("another IP was limited: %d", w.Code)
	}
	h.clock.Advance(6 * time.Second)
	if w := h.get("/auth/login", ip); w.Code != http.StatusOK {
		t.Fatalf("after 6 s: %d", w.Code)
	}
}

func TestOwnerAPIRateLimit(t *testing.T) {
	h := newHarness(t)
	for i := 0; i < 120; i++ {
		if w := h.get("/api/v1/setup", withSession()); w.Code != http.StatusOK {
			t.Fatalf("request %d: %d", i+1, w.Code)
		}
	}
	if w := h.get("/api/v1/setup", withSession()); w.Code != http.StatusTooManyRequests {
		t.Fatalf("121st request: %d", w.Code)
	}
}

func signed(h *harness, sprite string, key []byte, body string, at time.Time) []reqOpt {
	return []reqOpt{
		withHeader(proto.HeaderSprite, sprite),
		withHeader(proto.HeaderSignature, proto.Sign(key, []byte(body), at)),
	}
}

func TestHelperRoutesHMAC(t *testing.T) {
	key := newFakeHelper().keys["mason"]
	body := `{"v":1,"sprite":"mason","seq":1}`
	cases := []struct {
		name string
		opts func(h *harness) []reqOpt
		want int
	}{
		{"valid", func(h *harness) []reqOpt { return signed(h, "mason", key, body, h.clock.Now()) }, http.StatusOK},
		{"wrong key", func(h *harness) []reqOpt {
			return signed(h, "mason", []byte("ffffffffffffffffffffffffffffffff"), body, h.clock.Now())
		}, http.StatusUnauthorized},
		{"expired", func(h *harness) []reqOpt { return signed(h, "mason", key, body, h.clock.Now().Add(-301*time.Second)) }, http.StatusUnauthorized},
		{"future", func(h *harness) []reqOpt { return signed(h, "mason", key, body, h.clock.Now().Add(301*time.Second)) }, http.StatusUnauthorized},
		{"missing signature", func(*harness) []reqOpt { return []reqOpt{withHeader(proto.HeaderSprite, "mason")} }, http.StatusUnauthorized},
		{"missing sprite", func(h *harness) []reqOpt {
			return []reqOpt{withHeader(proto.HeaderSignature, proto.Sign(key, []byte(body), h.clock.Now()))}
		}, http.StatusUnauthorized},
		{"unknown sprite", func(h *harness) []reqOpt { return signed(h, "other", key, body, h.clock.Now()) }, http.StatusUnauthorized},
		{"malformed", func(*harness) []reqOpt {
			return []reqOpt{withHeader(proto.HeaderSprite, "mason"), withHeader(proto.HeaderSignature, "t=abc,v1=zz")}
		}, http.StatusUnauthorized},
	}
	for _, path := range []string{"/api/v1/heartbeat", "/api/v1/saves", "/api/v1/env"} {
		for _, c := range cases {
			h := newHarness(t)
			w := h.do("POST", path, jsonBody(body), c.opts(h)...)
			if w.Code != c.want {
				t.Errorf("%s %s: status %d, want %d (%s)", path, c.name, w.Code, c.want, w.Body)
			}
		}
	}

	h := newHarness(t)
	opts := signed(h, "mason", key, body, h.clock.Now())
	tampered := h.do("POST", "/api/v1/heartbeat", jsonBody(body+" "), opts...)
	if tampered.Code != http.StatusUnauthorized {
		t.Fatalf("tampered body accepted: %d", tampered.Code)
	}
	if len(h.helper.beats) != 0 {
		t.Fatal("helper saw a rejected heartbeat")
	}
	big := strings.Repeat("x", maxBody+1)
	w := h.do("POST", "/api/v1/saves", jsonBody(big), signed(h, "mason", key, big, h.clock.Now())...)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized body: %d", w.Code)
	}
	if logs := h.logs.String(); strings.Contains(logs, string(key)) || strings.Contains(logs, `"seq":1`) {
		t.Fatalf("key or body in logs: %s", logs)
	}
}

func TestHeartbeatRateLimit(t *testing.T) {
	h := newHarness(t)
	key := h.helper.keys["mason"]
	beat := func() int {
		body := `{"seq":1}`
		return h.do("POST", "/api/v1/heartbeat", jsonBody(body), signed(h, "mason", key, body, h.clock.Now())...).Code
	}
	if c := beat(); c != http.StatusOK {
		t.Fatalf("first heartbeat: %d", c)
	}
	h.clock.Advance(time.Second)
	if c := beat(); c != http.StatusTooManyRequests {
		t.Fatalf("second heartbeat within 2 s: %d", c)
	}
	h.clock.Advance(time.Second)

	// Forged heartbeats must not use up the Sprite's slot.
	for i := 0; i < 5; i++ {
		body := `{"seq":2}`
		w := h.do("POST", "/api/v1/heartbeat", jsonBody(body), signed(h, "mason", []byte("forged-key-forged-key-forged-key"), body, h.clock.Now())...)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("forged heartbeat: %d", w.Code)
		}
	}
	if c := beat(); c != http.StatusOK {
		t.Fatalf("heartbeat after 2 s: %d", c)
	}
	if len(h.helper.beats) != 2 {
		t.Fatalf("helper got %d heartbeats, want 2", len(h.helper.beats))
	}
	saves := 0
	for i := 0; i < 3; i++ {
		body := `{"seq":5}`
		if h.do("POST", "/api/v1/saves", jsonBody(body), signed(h, "mason", key, body, h.clock.Now())...).Code == http.StatusOK {
			saves++
		}
	}
	if saves != 3 {
		t.Fatalf("saves were rate limited: %d of 3 accepted", saves)
	}
}

func TestHealthz(t *testing.T) {
	h := newHarness(t)
	w := h.get("/healthz")
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"ok":true,"version":"1.2.3"}` {
		t.Fatalf("healthz: %d %q", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json; charset=utf-8" {
		t.Fatalf("content type %q", ct)
	}
}

func TestPostReportNeedsConfirmToken(t *testing.T) {
	h := newHarness(t)
	h.backend.postURL = "https://community.fly.io/t/understudy/99"
	h.backend.reports[5] = view.Report{ID: 5, StepInID: 42, Markdown: "# mason froze\n\nExact text to post.", DraftedBy: "ollama"}

	if w := h.do("POST", "/api/v1/reports/6/post", jsonBody(`{}`), owner()...); w.Code != http.StatusNotFound {
		t.Fatalf("token issued for an unknown report: %d", w.Code)
	}

	w := h.do("POST", "/api/v1/reports/5/post", jsonBody(`{"confirm_token":"made-up"}`), owner()...)
	if w.Code != http.StatusConflict || len(h.backend.posted) != 0 {
		t.Fatalf("made-up token: %d, posted %v", w.Code, h.backend.posted)
	}

	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{}`), owner()...)
	var issued struct {
		ConfirmToken string      `json:"confirm_token"`
		Report       view.Report `json:"report"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &issued); err != nil || issued.ConfirmToken == "" || len(h.backend.posted) != 0 {
		t.Fatalf("issue: %d %s, posted %v", w.Code, w.Body, h.backend.posted)
	}
	if issued.Report.Markdown != h.backend.reports[5].Markdown {
		t.Fatalf("dialog text %q isn't the report the keeper holds", issued.Report.Markdown)
	}

	other := h.do("POST", "/api/v1/reports/6/post", jsonBody(`{"confirm_token":"`+issued.ConfirmToken+`"}`), owner()...)
	if other.Code != http.StatusConflict {
		t.Fatalf("token used for another report: %d", other.Code)
	}

	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{}`), owner()...)
	_ = json.Unmarshal(w.Body.Bytes(), &issued)
	h.clock.Advance(5*time.Minute + time.Second)
	if late := h.do("POST", "/api/v1/reports/5/post", jsonBody(`{"confirm_token":"`+issued.ConfirmToken+`"}`), owner()...); late.Code != http.StatusConflict {
		t.Fatalf("expired token: %d", late.Code)
	}

	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{}`), owner()...)
	_ = json.Unmarshal(w.Body.Bytes(), &issued)
	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{"confirm_token":"`+issued.ConfirmToken+`"}`), owner()...)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), h.backend.postURL) {
		t.Fatalf("post: %d %s", w.Code, w.Body)
	}
	if again := h.do("POST", "/api/v1/reports/5/post", jsonBody(`{"confirm_token":"`+issued.ConfirmToken+`"}`), owner()...); again.Code != http.StatusConflict {
		t.Fatalf("token reused: %d", again.Code)
	}
	if len(h.backend.posted) != 1 {
		t.Fatalf("posted %d times", len(h.backend.posted))
	}

	h.backend.postErr = &view.UserError{Code: "forum", Message: "Title has already been used", Status: http.StatusUnprocessableEntity}
	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{}`), owner()...)
	_ = json.Unmarshal(w.Body.Bytes(), &issued)
	w = h.do("POST", "/api/v1/reports/5/post", jsonBody(`{"confirm_token":"`+issued.ConfirmToken+`"}`), owner()...)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "Title has already been used") {
		t.Fatalf("forum error not passed word for word: %d %s", w.Code, w.Body)
	}
}

func TestStaticFiles(t *testing.T) {
	h := newHarness(t)
	if w := h.get("/static/"); w.Code != http.StatusNotFound {
		t.Fatalf("directory listing: %d", w.Code)
	}
	if w := h.get("/static/../templates/layout.html"); w.Code == http.StatusOK {
		t.Fatalf("path escape served a file")
	}
	url := h.s.assets["app.js"]
	w := h.get(url)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Cache-Control"), "immutable") {
		t.Fatalf("hashed asset: %d %q", w.Code, w.Header().Get("Cache-Control"))
	}
	if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") {
		t.Fatalf("app.js content type %q", w.Header().Get("Content-Type"))
	}
}

func TestAPIValidation(t *testing.T) {
	h := newHarness(t)
	w := h.do("POST", "/api/v1/sprites", jsonBody(`{"name":"mason","save_interval_s":5}`), owner()...)
	if w.Code != http.StatusBadRequest || len(h.backend.watched) != 0 {
		t.Fatalf("interval 5 s accepted: %d", w.Code)
	}
	w = h.do("POST", "/api/v1/sprites", jsonBody(`{"name":`), owner()...)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", w.Code)
	}
	w = h.do("POST", "/api/v1/sprites", jsonBody(`{"name":"mason","save_interval_s":30,"auto_step_in":true,"skip_paths":["tmp"],"rehearse":"weekly"}`), owner()...)
	if w.Code != http.StatusAccepted || len(h.backend.watched) != 1 || h.backend.watched[0].Rehearse != "weekly" {
		t.Fatalf("watch: %d %+v", w.Code, h.backend.watched)
	}
	h.backend.org = []view.OrgSprite{{Name: "mason"}, {Name: "understudy-keeper"}, {Name: "understudy-drill-mason-202611281420"}}
	w = h.get("/api/v1/org-sprites", withSession())
	if strings.Contains(w.Body.String(), "understudy-") || !strings.Contains(w.Body.String(), "mason") {
		t.Fatalf("org sprites: %s", w.Body)
	}
	w = h.do("POST", "/api/v1/sprites/mason/step-in", jsonBody(`{"confirm":"mason"}`), owner()...)
	if w.Code != http.StatusAccepted || h.backend.stepInBy[0] != "mason/mason" || !strings.Contains(w.Body.String(), `"stepin_id":42`) {
		t.Fatalf("step in: %d %s", w.Code, w.Body)
	}
	h.backend.testErr = &view.UserError{Code: "pushover", Message: "user identifier is not a valid user, group, or subscribed user key", Status: 400}
	w = h.do("POST", "/api/v1/notifications/test", nil, owner()...)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "user identifier is not a valid user, group, or subscribed user key") {
		t.Fatalf("pushover error: %d %s", w.Code, w.Body)
	}
	w = h.do("PATCH", "/api/v1/settings", jsonBody(`{"pushover_key":"uQiRzpo4DXghDmr9QzzfQu27cmVRsG"}`), owner()...)
	if w.Code != http.StatusOK || *h.backend.updated[0].PushoverKey != "uQiRzpo4DXghDmr9QzzfQu27cmVRsG" {
		t.Fatalf("settings: %d", w.Code)
	}
	if strings.Contains(h.logs.String(), "uQiRzpo4DXghDmr9QzzfQu27cmVRsG") {
		t.Fatal("Pushover user key in logs")
	}
}
