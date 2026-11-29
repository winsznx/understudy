package web

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

// events streams the owner's updates (PRD 16.1, F14 AC2).
func (s *server) events(w http.ResponseWriter, r *http.Request, _ session) {
	s.stream(w, r, s.backend.Subscribe(r.Context(), false), func(u view.Update) (view.Update, bool) { return u, true })
}

// demoEvents streams the public demo board. The keeper's demo
// subscription is already limited to understudy-demo Sprites; the filter
// here is a second wall, so a keeper bug still can't put another Sprite's
// name on a public page.
func (s *server) demoEvents(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx := r.Context()
	f := newDemoFilter()
	if b, err := s.backend.DemoBoard(ctx); err == nil {
		f.board(b)
	}
	s.stream(w, r, s.backend.Subscribe(ctx, true), f.update)
}

func (s *server) stream(w http.ResponseWriter, r *http.Request, updates <-chan view.Update, keep func(view.Update) (view.Update, bool)) {
	ctx := r.Context()
	rc := http.NewResponseController(w)
	// The keeper's http.Server may set a write timeout for ordinary pages;
	// a stream has to outlive it.
	_ = rc.SetWriteDeadline(time.Time{})

	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := w.Write([]byte(": connected\n\n")); err != nil {
		return
	}
	if err := rc.Flush(); err != nil {
		return
	}

	tick := time.NewTicker(s.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !writeFlush(w, rc, []byte(": ping\n\n")) {
				return
			}
		case u, ok := <-updates:
			if !ok {
				return
			}
			u, ok = keep(u)
			if !ok {
				continue
			}
			b, err := json.Marshal(u)
			if err != nil {
				s.log.ErrorContext(ctx, "encode update", "err", err)
				continue
			}
			msg := make([]byte, 0, len(b)+24)
			msg = append(msg, "event: update\ndata: "...)
			msg = append(msg, b...)
			msg = append(msg, "\n\n"...)
			if !writeFlush(w, rc, msg) {
				return
			}
		}
	}
}

func writeFlush(w http.ResponseWriter, rc *http.ResponseController, b []byte) bool {
	if _, err := w.Write(b); err != nil {
		return false
	}
	return rc.Flush() == nil
}

// demoFilter passes only cards the keeper marked Demo, with their actions
// and incident links stripped because the demo board has no buttons, and
// step-in updates only for a Sprite already seen as a demo card. Timeline
// entries are owner-only and never pass.
type demoFilter struct {
	names map[string]bool
}

func newDemoFilter() *demoFilter {
	return &demoFilter{names: make(map[string]bool)}
}

func (f *demoFilter) board(b view.Board) view.Board {
	out := view.Board{Cards: make([]view.Card, 0, len(b.Cards))}
	for _, c := range b.Cards {
		if c.Demo {
			f.names[c.Name] = true
			out.Cards = append(out.Cards, demoCard(c))
		}
	}
	sortCards(out.Cards)
	return out
}

func (f *demoFilter) update(u view.Update) (view.Update, bool) {
	var out view.Update
	if u.Card != nil && u.Card.Demo {
		f.names[u.Card.Name] = true
		c := demoCard(*u.Card)
		out.Card = &c
	}
	if u.Board != nil {
		b := f.board(*u.Board)
		out.Board = &b
	}
	if u.StepIn != nil && f.names[u.StepIn.Old] {
		st := *u.StepIn
		out.StepIn = &st
	}
	return out, out.Card != nil || out.Board != nil || out.StepIn != nil
}

func demoCard(c view.Card) view.Card {
	c.CanStepIn = false
	c.CanKeepWaiting = false
	c.IncidentID = 0
	return c
}
