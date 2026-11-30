package web

import (
	"context"
	"net/http"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

// landingDemoWait bounds how long the public landing page waits for the
// demo board. The live strip is optional, so a slow keeper leaves it empty
// rather than holding the page.
const landingDemoWait = 800 * time.Millisecond

type landingData struct {
	// Demo holds demo Sprites only, already passed through the demo
	// filter, for the "live right now" strip.
	Demo     []view.Card
	SignedIn bool
}

// home serves the board to a signed-in owner and the landing page to
// everyone else.
func (s *server) home(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if sess, ok := s.session(w, r); ok {
		s.boardPage(w, r, sess)
		return
	}
	s.landing(w, r, false)
}

// aboutPage is the landing page at a fixed address, for owners too.
func (s *server) aboutPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, ok := s.session(w, r)
	s.landing(w, r, ok)
}

func (s *server) landing(w http.ResponseWriter, r *http.Request, signedIn bool) {
	ctx, cancel := context.WithTimeout(r.Context(), landingDemoWait)
	b, err := s.backend.DemoBoard(ctx)
	cancel()
	if err != nil {
		s.log.DebugContext(r.Context(), "landing demo board", "err", err)
		b = view.Board{}
	}
	data := landingData{Demo: newDemoFilter().board(b).Cards, SignedIn: signedIn}
	s.renderPage(w, r, http.StatusOK, "landing", layout{Title: "Understudy", Landing: true, Data: data})
}
