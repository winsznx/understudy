package web

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/winsznx/understudy/internal/view"
)

const (
	minSaveInterval = 15
	maxSaveInterval = 300
)

func pathID(r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return id, err == nil && id > 0
}

func (s *server) apiSprites(w http.ResponseWriter, r *http.Request, _ session) {
	b, err := s.backend.Board(r.Context())
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	sortCards(b.Cards)
	writeJSON(w, http.StatusOK, b)
}

// apiOrgSprites lists the picker's Sprites. The keeper already hides
// watched Sprites and standbys; Understudy's own Sprites are dropped here
// as well, because watching one is always refused (E24, E25).
func (s *server) apiOrgSprites(w http.ResponseWriter, r *http.Request, _ session) {
	list, err := s.backend.OrgSprites(r.Context())
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	out := make([]view.OrgSprite, 0, len(list))
	for _, sp := range list {
		if strings.HasPrefix(sp.Name, "understudy-") {
			continue
		}
		out = append(out, sp)
	}
	writeJSON(w, http.StatusOK, struct {
		Sprites []view.OrgSprite `json:"sprites"`
	}{out})
}

func validInterval(n int) bool {
	return n >= minSaveInterval && n <= maxSaveInterval
}

func (s *server) apiWatch(w http.ResponseWriter, r *http.Request, _ session) {
	var req view.WatchRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "bad_request", textErrPickSprite)
		return
	}
	if !validInterval(req.SaveIntervalS) {
		writeError(w, http.StatusBadRequest, "bad_interval", textErrInterval)
		return
	}
	if err := s.backend.Watch(r.Context(), req); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, okBody{OK: true})
}

func (s *server) apiUpdateSprite(w http.ResponseWriter, r *http.Request, _ session) {
	var set view.SpriteSettings
	if !decodeJSON(w, r, &set) {
		return
	}
	if !validInterval(set.SaveIntervalS) {
		writeError(w, http.StatusBadRequest, "bad_interval", textErrInterval)
		return
	}
	if err := s.backend.UpdateSprite(r.Context(), r.PathValue("name"), set); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

func (s *server) apiStopWatching(w http.ResponseWriter, r *http.Request, _ session) {
	var req view.StopRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if err := s.backend.StopWatching(r.Context(), r.PathValue("name"), req); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

func (s *server) apiStepIn(w http.ResponseWriter, r *http.Request, _ session) {
	var req struct {
		Confirm string `json:"confirm"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	id, err := s.backend.StepInNow(r.Context(), r.PathValue("name"), req.Confirm)
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, struct {
		StepInID int64 `json:"stepin_id"`
	}{id})
}

func (s *server) apiKeepWaiting(w http.ResponseWriter, r *http.Request, _ session) {
	if err := s.backend.KeepWaiting(r.Context(), r.PathValue("name")); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}

func (s *server) apiStartRehearsal(w http.ResponseWriter, r *http.Request, _ session) {
	id, err := s.backend.StartRehearsal(r.Context(), r.PathValue("name"))
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, struct {
		RehearsalID int64 `json:"rehearsal_id"`
	}{id})
}

func (s *server) apiStepInView(w http.ResponseWriter, r *http.Request, _ session) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
		return
	}
	st, err := s.backend.StepInView(r.Context(), id)
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

type reportBody struct {
	ID         int64  `json:"id"`
	IncidentID int64  `json:"incident_id"`
	Markdown   string `json:"markdown"`
	DraftedBy  string `json:"drafted_by"`
	PostedURL  string `json:"posted_url,omitempty"`
}

func (s *server) apiReport(w http.ResponseWriter, r *http.Request, _ session) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
		return
	}
	incidentID, ok := s.reports.incident(id)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
		return
	}
	inc, err := s.backend.Incident(r.Context(), incidentID)
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	if inc.ReportID != id {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
		return
	}
	writeJSON(w, http.StatusOK, reportBody{
		ID:         inc.ReportID,
		IncidentID: inc.ID,
		Markdown:   inc.ReportMarkdown,
		DraftedBy:  inc.DraftedBy,
		PostedURL:  inc.PostedURL,
	})
}

// apiPostReport is the forum post's two steps on one route. Without a
// confirm_token it only issues one, which the dialog asks for when it
// opens; with a token it posts. Posting therefore always needs a second,
// deliberate request from the same session within five minutes.
func (s *server) apiPostReport(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := pathID(r)
	if !ok {
		writeError(w, http.StatusNotFound, "not_found", textErrNotFound)
		return
	}
	var req struct {
		ConfirmToken string `json:"confirm_token"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ConfirmToken == "" {
		writeJSON(w, http.StatusOK, struct {
			ConfirmToken string `json:"confirm_token"`
			ExpiresInS   int    `json:"expires_in_s"`
		}{s.confirms.issue(id, sess.key), int(confirmTTL.Seconds())})
		return
	}
	if !s.confirms.redeem(req.ConfirmToken, id, sess.key) {
		writeError(w, http.StatusConflict, "confirm_expired", textErrConfirmToken)
		return
	}
	url, err := s.backend.PostReport(r.Context(), id)
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		URL string `json:"url"`
	}{url})
}

func (s *server) apiSetup(w http.ResponseWriter, r *http.Request, _ session) {
	st, err := s.backend.Setup(r.Context(), r.URL.Query().Get("recheck") == "1")
	if err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *server) apiTestNotification(w http.ResponseWriter, r *http.Request, _ session) {
	if err := s.backend.TestNotification(r.Context()); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}{true, textSetupTestSent})
}

func (s *server) apiUpdateSettings(w http.ResponseWriter, r *http.Request, _ session) {
	var u view.SettingsUpdate
	if !decodeJSON(w, r, &u) {
		return
	}
	if u.DefaultSaveInterval != nil && !validInterval(*u.DefaultSaveInterval) {
		writeError(w, http.StatusBadRequest, "bad_interval", textErrInterval)
		return
	}
	if err := s.backend.UpdateSettings(r.Context(), u); err != nil {
		s.writeBackendError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, okBody{OK: true})
}
