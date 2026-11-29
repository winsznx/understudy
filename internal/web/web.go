// Package web is the keeper's HTTP layer: the owner's screens, the owner
// JSON API, the SSE streams, the public demo board and the HMAC-signed
// helper routes (PRD 10 and 16.1). It reads and changes keeper state only
// through view.Backend, view.Helper and view.Auth, so every screen state can
// be produced in tests from plain values.
package web

import (
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"

	"github.com/winsznx/understudy/internal/view"
)

// Config wires the web layer to the keeper.
type Config struct {
	Backend view.Backend
	Helper  view.Helper
	Auth    view.Auth
	// Templates holds the *.html templates at its root; Static holds the
	// files served under /static/. Both are normally the embedded
	// webassets.Templates() and webassets.Static().
	Templates fs.FS
	Static    fs.FS
	// Version is reported by /healthz.
	Version string
	// Now is the clock for sessions, rate limits and signatures; nil means
	// time.Now.
	Now    func() time.Time
	Logger *slog.Logger
	// SecureCookies marks the session cookie Secure and gives it the
	// __Host- prefix. Only a local plain-HTTP run turns it off, because
	// browsers drop Secure cookies set over HTTP.
	SecureCookies bool
}

const (
	sessionTTL = 12 * time.Hour

	// boardWait is how long the board page waits for the keeper before it
	// renders the loading skeleton and lets app.js fill the cards in.
	boardWait = 1500 * time.Millisecond

	// sweepEvery debounces the E2 sweep, which every board open asks for.
	sweepEvery   = 10 * time.Second
	sweepTimeout = 30 * time.Second

	sseHeartbeat = 15 * time.Second
)

// Connector roles as internal/gateway names them. The web layer only needs
// them to say why a button is disabled (F2 AC3).
const (
	roleSprites   = "sprites"
	roleBox       = "box"
	rolePushover  = "pushover"
	roleDiscourse = "discourse"
)

// CodeStarting is the view.UserError code a Backend returns while the
// keeper is still opening its database; pages answer with the "waking up"
// screen and a 503 instead of an error.
const CodeStarting = "starting"

type server struct {
	backend view.Backend
	helper  view.Helper
	auth    view.Auth
	static  fs.FS
	version string
	now     func() time.Time
	log     *slog.Logger
	secure  bool

	pages  map[string]*template.Template
	assets map[string]string

	markdown goldmark.Markdown
	policy   *bluemonday.Policy

	authLimit *limiter
	apiLimit  *limiter
	beatLimit *limiter

	confirms *confirmStore
	reports  *reportIndex

	boardWait time.Duration
	heartbeat time.Duration

	sweepMu   sync.Mutex
	lastSweep time.Time

	mux *http.ServeMux
}

// New builds the keeper's HTTP handler. It fails only when the templates
// or static files can't be read or parsed.
func New(cfg Config) (http.Handler, error) {
	s, err := newServer(cfg)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func newServer(cfg Config) (*server, error) {
	if cfg.Backend == nil || cfg.Helper == nil || cfg.Auth == nil {
		return nil, errors.New("web: Backend, Helper and Auth are required")
	}
	if cfg.Templates == nil || cfg.Static == nil {
		return nil, errors.New("web: Templates and Static are required")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	s := &server{
		backend:   cfg.Backend,
		helper:    cfg.Helper,
		auth:      cfg.Auth,
		static:    cfg.Static,
		version:   cfg.Version,
		now:       now,
		log:       log,
		secure:    cfg.SecureCookies,
		markdown:  goldmark.New(goldmark.WithExtensions(extension.GFM)),
		policy:    bluemonday.UGCPolicy(),
		authLimit: newLimiter(10, time.Minute, now),
		apiLimit:  newLimiter(120, time.Minute, now),
		beatLimit: newLimiter(1, 2*time.Second, now),
		confirms:  newConfirmStore(now),
		reports:   newReportIndex(),
		boardWait: boardWait,
		heartbeat: sseHeartbeat,
	}
	assets, err := hashAssets(cfg.Static)
	if err != nil {
		return nil, err
	}
	s.assets = assets
	pages, err := parsePages(cfg.Templates, s.funcs())
	if err != nil {
		return nil, err
	}
	s.pages = pages
	s.mux = s.routes()
	return s, nil
}

func (s *server) routes() *http.ServeMux {
	m := http.NewServeMux()

	m.HandleFunc("GET /{$}", s.page(s.boardPage))
	m.HandleFunc("GET /sprites/{name}", s.page(s.detailPage))
	m.HandleFunc("GET /incidents/{id}", s.page(s.incidentPage))
	m.HandleFunc("GET /rehearsals/{id}", s.page(s.rehearsalPage))
	m.HandleFunc("GET /setup", s.page(s.setupPage))
	m.HandleFunc("GET /settings", s.page(s.settingsPage))
	m.HandleFunc("GET /demo", s.demoPage)

	m.HandleFunc("GET /auth/login", s.authLimited(s.login))
	m.HandleFunc("POST /auth/logout", s.authLimited(s.api(s.logout)))

	m.HandleFunc("GET /api/v1/events", s.api(s.events))
	m.HandleFunc("GET /api/v1/demo/events", s.demoEvents)
	m.HandleFunc("GET /api/v1/sprites", s.api(s.apiSprites))
	m.HandleFunc("GET /api/v1/org-sprites", s.api(s.apiOrgSprites))
	m.HandleFunc("POST /api/v1/sprites", s.api(s.apiWatch))
	m.HandleFunc("PATCH /api/v1/sprites/{name}", s.api(s.apiUpdateSprite))
	m.HandleFunc("DELETE /api/v1/sprites/{name}", s.api(s.apiStopWatching))
	m.HandleFunc("POST /api/v1/sprites/{name}/step-in", s.api(s.apiStepIn))
	m.HandleFunc("POST /api/v1/sprites/{name}/keep-waiting", s.api(s.apiKeepWaiting))
	m.HandleFunc("POST /api/v1/sprites/{name}/rehearsals", s.api(s.apiStartRehearsal))
	m.HandleFunc("GET /api/v1/stepins/{id}", s.api(s.apiStepInView))
	m.HandleFunc("GET /api/v1/reports/{id}", s.api(s.apiReport))
	m.HandleFunc("POST /api/v1/reports/{id}/post", s.api(s.apiPostReport))
	m.HandleFunc("GET /api/v1/setup", s.api(s.apiSetup))
	m.HandleFunc("POST /api/v1/notifications/test", s.api(s.apiTestNotification))
	// The settings screen (PRD 10.10) needs somewhere to save to, and 16.1
	// lists no route for it.
	m.HandleFunc("PATCH /api/v1/settings", s.api(s.apiUpdateSettings))

	m.HandleFunc("POST /api/v1/heartbeat", s.helperRoute(s.helper.Heartbeat, true))
	m.HandleFunc("POST /api/v1/saves", s.helperRoute(s.helper.SaveRecorded, false))
	m.HandleFunc("POST /api/v1/env", s.helperRoute(s.helper.EnvManifest, false))

	m.HandleFunc("GET /healthz", s.healthz)
	m.HandleFunc("GET /static/", s.serveStatic)

	// Unknown /api/ paths answer 401 before 404, so the route list can't be
	// probed without a session.
	m.HandleFunc("/api/", s.api(func(w http.ResponseWriter, _ *http.Request, _ session) {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
	}))
	m.HandleFunc("/", s.notFound)
	return m
}

// ServeHTTP adds the PRD 16.1 security headers to every response, whatever
// handler (or the mux's own 404 and 405) writes it, and logs the request.
func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Permissions-Policy", "()")

	start := s.now()
	rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
	s.mux.ServeHTTP(rec, r)

	level := slog.LevelDebug
	if rec.status >= 400 {
		level = slog.LevelInfo
	}
	// Only the path is logged: the sign-in token travels in the query
	// string, and bodies may carry the Pushover user key.
	s.log.Log(r.Context(), level, "http",
		"method", r.Method,
		"path", r.URL.Path,
		"status", rec.status,
		"ms", s.now().Sub(start).Milliseconds(),
	)
}

func (s *server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		OK      bool   `json:"ok"`
		Version string `json:"version"`
	}{true, s.version})
}

// statusRecorder remembers the status for the request log. Unwrap keeps
// http.ResponseController able to flush SSE through it.
type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wroteHeader = true
	return r.ResponseWriter.Write(b)
}

func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }
