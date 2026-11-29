package web

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"net"
	"net/http"
	"strings"

	"github.com/winsznx/understudy/internal/view"
)

// session is a validated owner session. key is a hash of the raw token, so
// per-session state (rate limits, forum confirmations) never holds the
// token itself.
type session struct {
	raw  string
	csrf string
	key  string
}

type ownerHandler func(http.ResponseWriter, *http.Request, session)

func (s *server) cookieName() string {
	if s.secure {
		return "__Host-understudy"
	}
	return "understudy"
}

func (s *server) setSessionCookie(w http.ResponseWriter, raw string) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(),
		Value:    raw,
		Path:     "/",
		MaxAge:   int(sessionTTL.Seconds()),
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

func (s *server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cookieName(),
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   s.secure,
		SameSite: http.SameSiteStrictMode,
	})
}

// session validates the cookie and, because view.Auth slides the expiry on
// every check, re-sends the cookie so the browser's copy slides with it.
func (s *server) session(w http.ResponseWriter, r *http.Request) (session, bool) {
	c, err := r.Cookie(s.cookieName())
	if err != nil || c.Value == "" {
		return session{}, false
	}
	csrf, ok := s.auth.Session(r.Context(), c.Value)
	if !ok || csrf == "" {
		return session{}, false
	}
	s.setSessionCookie(w, c.Value)
	sum := sha256.Sum256([]byte(c.Value))
	return session{raw: c.Value, csrf: csrf, key: string(sum[:])}, true
}

// page guards an owner HTML page: without a session the owner sees the
// "signed out" screen and no data.
func (s *server) page(h ownerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sess, ok := s.session(w, r)
		if !ok {
			s.renderMessage(w, r, http.StatusUnauthorized, messagePage{Text: textSessionExpired})
			return
		}
		h(w, r, sess)
	}
}

// api guards an owner API route: 401 without a session, 429 past 120
// requests a minute per session, and 403 on any state-changing request
// whose X-CSRF-Token doesn't match the session's (F1 AC3, AC4).
func (s *server) api(h ownerHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		sess, ok := s.session(w, r)
		if !ok {
			writeError(w, http.StatusUnauthorized, "unauthorized", textErrUnauthorized)
			return
		}
		if ok, wait := s.apiLimit.allow(sess.key); !ok {
			writeRateLimited(w, wait)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			got := r.Header.Get("X-CSRF-Token")
			if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(sess.csrf)) != 1 {
				writeError(w, http.StatusForbidden, "csrf", textErrCSRF)
				return
			}
		}
		h(w, r, sess)
	}
}

// authLimited allows 10 requests a minute per client IP on /auth/*.
func (s *server) authLimited(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ok, wait := s.authLimit.allow(clientIP(r)); !ok {
			writeRateLimited(w, wait)
			return
		}
		h(w, r)
	}
}

// clientIP prefers Fly-Client-IP, which Fly's proxy sets to the real
// client address; RemoteAddr is the proxy itself there.
func clientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("Fly-Client-IP")); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// login redeems a one-time sign-in link (PRD 10.1, F1 AC2).
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	token := r.URL.Query().Get("t")
	if token == "" {
		s.renderSignIn(w, r, http.StatusOK, signInPage{Text: textSignInDefault})
		return
	}
	raw, _, err := s.auth.RedeemLogin(r.Context(), token)
	if err != nil {
		ue, ok := userError(err)
		switch {
		case ok && ue.Code == view.ErrLinkExpired.Code:
			s.renderSignIn(w, r, http.StatusGone, signInPage{Text: textSignInExpired, Command: textSignInCommand})
		case ok && ue.Code == view.ErrLinkUsed.Code:
			s.renderSignIn(w, r, http.StatusGone, signInPage{Text: textSignInUsed})
		case ok:
			s.renderSignIn(w, r, http.StatusBadRequest, signInPage{Text: ue.Message, Command: textSignInCommand})
		default:
			s.log.ErrorContext(r.Context(), "sign-in failed", "err", err)
			s.renderMessage(w, r, http.StatusInternalServerError, messagePage{Text: pageErrorText(textErrInternal)})
		}
		return
	}
	s.setSessionCookie(w, raw)
	http.Redirect(w, r, s.afterLogin(r.Context()), http.StatusSeeOther)
}

// afterLogin sends the owner to Setup while a required connector isn't
// ready, because nothing else works until it is.
func (s *server) afterLogin(ctx context.Context) string {
	st, err := s.backend.Setup(ctx, false)
	if err != nil {
		return "/setup"
	}
	for _, row := range st.Rows {
		if !row.Optional && row.State != view.ConnOK {
			return "/setup"
		}
	}
	return "/"
}

func (s *server) logout(w http.ResponseWriter, r *http.Request, sess session) {
	if err := s.auth.Logout(r.Context(), sess.raw); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	s.clearSessionCookie(w)
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

type okBody struct {
	OK bool `json:"ok"`
}
