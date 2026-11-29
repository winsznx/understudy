package web

import (
	"context"
	"net/http"

	"github.com/winsznx/understudy/internal/proto"
)

// helperRoute serves a route that helpers on watched Sprites call, signed
// per PRD 16.2. Heartbeats are limited to one per 2 s per Sprite, counted
// only after the signature checks out: limiting first would let anyone
// spend a Sprite's slot with forged requests and starve its real
// heartbeats, which is exactly how a freeze would be hidden.
func (s *server) helperRoute(accept func(ctx context.Context, sprite string, body []byte) error, limited bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		body, ok := readBody(w, r)
		if !ok {
			return
		}
		sprite := r.Header.Get(proto.HeaderSprite)
		if sprite == "" {
			writeError(w, http.StatusUnauthorized, "bad_signature", textErrSignature)
			return
		}
		key, ok := s.helper.HelperKey(r.Context(), sprite)
		if !ok {
			writeError(w, http.StatusUnauthorized, "bad_signature", textErrSignature)
			return
		}
		if err := proto.Verify(key, body, r.Header.Get(proto.HeaderSignature), s.now()); err != nil {
			s.log.InfoContext(r.Context(), "helper signature rejected", "sprite", sprite, "path", r.URL.Path, "reason", err.Error())
			writeError(w, http.StatusUnauthorized, "bad_signature", textErrSignature)
			return
		}
		if limited {
			if ok, wait := s.beatLimit.allow(sprite); !ok {
				writeRateLimited(w, wait)
				return
			}
		}
		if err := accept(r.Context(), sprite, body); err != nil {
			s.writeBackendError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, okBody{OK: true})
	}
}
