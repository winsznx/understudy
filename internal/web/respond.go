package web

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/winsznx/understudy/internal/view"
)

const (
	contentJSON = "application/json; charset=utf-8"
	contentHTML = "text/html; charset=utf-8"

	// maxBody bounds every request body. Helper saves list parts and skipped
	// paths, which stay far below this; anything larger is a bug or abuse.
	maxBody = 1 << 20
)

type errorBody struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status = http.StatusInternalServerError
		b = []byte(`{"error":{"code":"internal","message":"` + textErrInternal + `"}}`)
	}
	w.Header().Set("Content-Type", contentJSON)
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, errorBody{Error: errorDetail{Code: code, Message: message}})
}

func writeRateLimited(w http.ResponseWriter, wait time.Duration) {
	secs := int(wait.Round(time.Second) / time.Second)
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeError(w, http.StatusTooManyRequests, "rate_limited", textErrRateLimited)
}

// userError unwraps a *view.UserError, whose message is written for the
// owner and safe to show word for word.
func userError(err error) (*view.UserError, bool) {
	var ue *view.UserError
	if errors.As(err, &ue) {
		return ue, true
	}
	return nil, false
}

// writeBackendError answers with the owner-facing message when the keeper
// gave one, and otherwise a generic sentence, logging the cause.
func (s *server) writeBackendError(w http.ResponseWriter, r *http.Request, err error) {
	if ue, ok := userError(err); ok {
		status := ue.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeError(w, status, ue.Code, ue.Message)
		return
	}
	s.log.ErrorContext(r.Context(), "backend call failed", "route", r.Pattern, "err", err)
	writeError(w, http.StatusInternalServerError, "internal", textErrInternal)
}

// readBody reads at most maxBody bytes, answering 413 itself when the body
// is larger.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", textErrTooLarge)
			return nil, false
		}
		writeError(w, http.StatusBadRequest, "bad_body", textErrBadJSON)
		return nil, false
	}
	return b, true
}

// decodeJSON reads a bounded JSON body into v. An empty body leaves v at its
// zero value, which suits routes whose fields are all optional.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	b, ok := readBody(w, r)
	if !ok {
		return false
	}
	if len(b) == 0 {
		return true
	}
	if err := json.Unmarshal(b, v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_json", textErrBadJSON)
		return false
	}
	return true
}
