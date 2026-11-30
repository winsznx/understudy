package web

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"math"
	"net/http"
	"path"
	"strings"
	"time"

	copytext "github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/view"
)

const (
	layoutFile   = "layout.html"
	partialsFile = "partials.html"
)

// parsePages parses each page together with its own copy of the shared
// layout and partials, so every page can define its own "content".
func parsePages(fsys fs.FS, funcs template.FuncMap) (map[string]*template.Template, error) {
	base, err := template.New(layoutFile).Funcs(funcs).ParseFS(fsys, layoutFile, partialsFile)
	if err != nil {
		return nil, fmt.Errorf("web: parse layout: %w", err)
	}
	names, err := fs.Glob(fsys, "*.html")
	if err != nil {
		return nil, fmt.Errorf("web: list templates: %w", err)
	}
	pages := make(map[string]*template.Template, len(names))
	for _, name := range names {
		if name == layoutFile || name == partialsFile {
			continue
		}
		t, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("web: clone layout for %s: %w", name, err)
		}
		if _, err := t.ParseFS(fsys, name); err != nil {
			return nil, fmt.Errorf("web: parse %s: %w", name, err)
		}
		pages[strings.TrimSuffix(name, ".html")] = t
	}
	for _, want := range []string{"board", "demo", "detail", "incident", "rehearsal", "setup", "settings", "signin", "message", "landing"} {
		if pages[want] == nil {
			return nil, fmt.Errorf("web: template %s.html is missing", want)
		}
	}
	return pages, nil
}

// hashAssets gives every static file a content-hashed URL, so browsers can
// cache them for a year and still pick up a new keeper's files at once.
func hashAssets(fsys fs.FS) (map[string]string, error) {
	assets := make(map[string]string)
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(b)
		assets[p] = "/static/" + p + "?v=" + hex.EncodeToString(sum[:6])
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("web: read static files: %w", err)
	}
	return assets, nil
}

// layout is what every template sees at its root.
type layout struct {
	Title string
	// CSRF is empty on public pages, which then carry no owner chrome.
	CSRF string
	Nav  string
	Demo bool
	// Landing switches to the public landing page's own chrome.
	Landing bool
	Data    any
}

func (s *server) renderPage(w http.ResponseWriter, r *http.Request, status int, name string, l layout) {
	p := s.pages[name]
	var buf bytes.Buffer
	if err := p.ExecuteTemplate(&buf, layoutFile, l); err != nil {
		s.log.ErrorContext(r.Context(), "render page", "page", name, "err", err)
		http.Error(w, textErrInternal, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", contentHTML)
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// messagePage is a one-sentence screen: the error pages of PRD 10.11.
type messagePage struct {
	Text     string
	LinkText string
	LinkURL  string
	// ReloadAfterMs makes app.js reload the page, for "waking up".
	ReloadAfterMs int
}

func (s *server) renderMessage(w http.ResponseWriter, r *http.Request, status int, m messagePage) {
	s.renderPage(w, r, status, "message", layout{Title: "Understudy", Data: m})
}

type signInPage struct {
	Text    string
	Command string
}

func (s *server) renderSignIn(w http.ResponseWriter, r *http.Request, status int, p signInPage) {
	s.renderPage(w, r, status, "signin", layout{Title: "Sign in", Data: p})
}

func pageErrorText(msg string) string {
	return fmt.Sprintf(textPageError, msg)
}

// pageError turns a backend error into the right screen: 404 for a
// missing thing, "waking up" while the keeper starts, and otherwise the
// keeper's own sentence. view.ErrStarting gets the "waking up" screen
// with a 503, so the page reloads itself instead of showing an error.
func (s *server) pageError(w http.ResponseWriter, r *http.Request, err error) {
	ue, ok := userError(err)
	switch {
	case ok && (ue.Status == http.StatusNotFound || ue.Code == view.ErrNotFound.Code):
		s.notFound(w, r)
	case ok && ue.Code == view.ErrStarting.Code:
		w.Header().Set("Retry-After", "2")
		s.renderMessage(w, r, http.StatusServiceUnavailable, messagePage{Text: textStarting, ReloadAfterMs: 2000})
	case ok:
		status := ue.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		s.renderMessage(w, r, status, messagePage{Text: pageErrorText(ue.Message), LinkText: textNotFoundLink, LinkURL: "/"})
	default:
		s.log.ErrorContext(r.Context(), "backend call failed", "route", r.Pattern, "err", err)
		s.renderMessage(w, r, http.StatusInternalServerError, messagePage{Text: pageErrorText(textErrInternal), LinkText: textNotFoundLink, LinkURL: "/"})
	}
}

func (s *server) notFound(w http.ResponseWriter, r *http.Request) {
	s.renderMessage(w, r, http.StatusNotFound, messagePage{Text: textNotFound, LinkText: textNotFoundLink, LinkURL: "/"})
}

// serveStatic serves files only, never directory listings.
func (s *server) serveStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	if name == "" || !fs.ValidPath(name) {
		s.notFound(w, r)
		return
	}
	info, err := fs.Stat(s.static, name)
	if err != nil || info.IsDir() {
		s.notFound(w, r)
		return
	}
	if r.URL.Query().Get("v") != "" {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFileFS(w, r, s.static, path.Clean(name))
}

func (s *server) funcs() template.FuncMap {
	return template.FuncMap{
		"asset": func(name string) string {
			if u, ok := s.assets[name]; ok {
				return u
			}
			return "/static/" + name
		},
		"inline":    inlineHTML,
		"timeTag":   timeTag,
		"dur":       stepDuration,
		"count":     func(n int) string { return copytext.Count(int64(n)) },
		"bytes":     copytext.Bytes,
		"sparkline": sparkline,
		"card":      func(c view.Card, readOnly bool) cardView { return cardView{Card: c, ReadOnly: readOnly} },
		"emptyCard": func() view.Card { return view.Card{} },
		"watchButton": func(blocked, id string) watchButton {
			return watchButton{Blocked: blocked, ID: id}
		},
		"stepCount": func(st view.StepIn) string { return stepProgress(st) },
		"lines":     func(xs []string) string { return strings.Join(xs, "\n") },
		"text":      textFor,
	}
}

// cardView is a card plus whether it's on the read-only demo board.
type cardView struct {
	Card     view.Card
	ReadOnly bool
}

// watchButton is the "Watch a Sprite" button, which the board shows in
// the hero or in its header; ID keeps the two reason lines distinct.
type watchButton struct {
	Blocked string
	ID      string
}

// inlineHTML renders the two inline marks the copy uses: `code` and
// **button names**. Everything else is escaped.
func inlineHTML(s string) template.HTML {
	var b strings.Builder
	parts := strings.Split(s, "`")
	if len(parts)%2 == 0 {
		// An unmatched backtick: treat the last one as a literal.
		last := len(parts) - 1
		parts[last-1] = parts[last-1] + "`" + parts[last]
		parts = parts[:last]
	}
	for i, p := range parts {
		if i%2 == 1 {
			b.WriteString("<code>")
			b.WriteString(html.EscapeString(p))
			b.WriteString("</code>")
			continue
		}
		bold := strings.Split(p, "**")
		if len(bold)%2 == 0 {
			last := len(bold) - 1
			bold[last-1] = bold[last-1] + "**" + bold[last]
			bold = bold[:last]
		}
		for j, q := range bold {
			if j%2 == 1 {
				b.WriteString("<strong>")
				b.WriteString(html.EscapeString(q))
				b.WriteString("</strong>")
				continue
			}
			b.WriteString(html.EscapeString(q))
		}
	}
	return template.HTML(b.String())
}

// timeTag renders a time in UTC with a machine-readable datetime; app.js
// rewrites the text into the owner's local time and keeps UTC in the title
// (PRD 10.5). mode is "time" (15:04:05) or "datetime" (28 Nov 15:04).
func timeTag(t time.Time, mode string) template.HTML {
	if t.IsZero() {
		return ""
	}
	u := t.UTC()
	layout := "15:04:05"
	if mode == "datetime" {
		layout = "2 Jan 15:04"
	}
	return template.HTML(fmt.Sprintf(`<time datetime="%s" title="%s" data-local="%s">%s UTC</time>`,
		u.Format(time.RFC3339),
		u.Format("2006-01-02 15:04:05")+" UTC",
		html.EscapeString(mode),
		u.Format(layout),
	))
}

// stepDuration formats a step's duration: 310 ms, 4.2 s, 41 s, 2 min 5 s.
func stepDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Second:
		return fmt.Sprintf("%d ms", d.Milliseconds())
	case d < 10*time.Second:
		return fmt.Sprintf("%.1f s", d.Seconds())
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Round(time.Second)/time.Second))
	default:
		d = d.Round(time.Second)
		return fmt.Sprintf("%d min %d s", int(d/time.Minute), int(d%time.Minute/time.Second))
	}
}

// stepProgress is the "Step 4 of 11" line for a step-in in progress.
func stepProgress(st view.StepIn) string {
	n := 0
	for i, step := range st.Steps {
		if step.Status == view.StepDoing || step.Status == view.StepFailed {
			n = i + 1
			break
		}
		if step.Status == view.StepDone {
			n = i + 1
		}
	}
	return fmt.Sprintf(textStepState, n, len(st.Steps))
}

const (
	sparkW = 160
	sparkH = 36
	sparkP = 3
)

// sparkline draws a signal's last hour as a small inline SVG. The chart is
// labelled by the visible summary beside it (id "signal-<i>"), which is its
// text alternative (F14 AC4).
func sparkline(sig view.Signal, i int) template.HTML {
	pts := make([]float64, 0, len(sig.Points))
	for _, p := range sig.Points {
		if !math.IsNaN(p) && !math.IsInf(p, 0) {
			pts = append(pts, p)
		}
	}
	if len(pts) < 2 {
		return ""
	}
	lo, hi := pts[0], pts[0]
	for _, p := range pts {
		lo, hi = math.Min(lo, p), math.Max(hi, p)
	}
	span := hi - lo
	var b strings.Builder
	var lastX, lastY float64
	for j, p := range pts {
		x := sparkP + float64(j)*(sparkW-2*sparkP)/float64(len(pts)-1)
		y := float64(sparkH) / 2
		if span > 0 {
			y = sparkH - sparkP - (p-lo)/span*(sparkH-2*sparkP)
		}
		if j > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "%.1f,%.1f", x, y)
		lastX, lastY = x, y
	}
	return template.HTML(fmt.Sprintf(
		`<svg class="spark" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-labelledby="signal-%d" focusable="false">`+
			`<line class="spark-base" x1="0" y1="%d" x2="%d" y2="%d"/>`+
			`<polyline class="spark-line" points="%s"/>`+
			`<circle class="spark-dot" cx="%.1f" cy="%.1f" r="2.5"/></svg>`,
		sparkW, sparkH, sparkW, sparkH, i,
		sparkH-1, sparkW, sparkH-1,
		b.String(), lastX, lastY))
}

// textFor exposes static copy to templates by key, so every word on a
// screen comes from text.go. An unknown key fails the render, which the
// screen tests catch.
func textFor(key string) (string, error) {
	if v, ok := templateText[key]; ok {
		return v, nil
	}
	return "", fmt.Errorf("web: no text for %q", key)
}
