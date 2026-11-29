package web

import (
	"context"
	"fmt"
	"html/template"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"

	copytext "github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/view"
)

// sortCards puts cards that need attention first, keeping the keeper's
// order otherwise (PRD 10.3).
func sortCards(cards []view.Card) {
	sort.SliceStable(cards, func(i, j int) bool {
		return cards[i].Attention && !cards[j].Attention
	})
}

type boardData struct {
	Board   view.Board
	Loading bool
	Error   string
	// WatchBlocked says why "Watch a Sprite" can't start (F2 AC3).
	WatchBlocked string
}

func (b boardData) Empty() bool { return !b.Loading && len(b.Board.Cards) == 0 }

func (s *server) boardPage(w http.ResponseWriter, r *http.Request, sess session) {
	s.sweep()
	ctx, cancel := context.WithTimeout(r.Context(), s.boardWait)
	b, err := s.backend.Board(ctx)
	timedOut := ctx.Err() != nil && r.Context().Err() == nil
	cancel()

	data := boardData{Board: b}
	switch {
	case err != nil && timedOut:
		data.Loading = true
		data.Board = view.Board{}
	case err != nil:
		data.Board = view.Board{}
		if ue, ok := userError(err); ok {
			data.Error = ue.Message
		} else {
			s.log.ErrorContext(r.Context(), "board", "err", err)
			data.Error = copytext.BoardError(err.Error())
		}
	default:
		data.Error = b.Error
		sortCards(data.Board.Cards)
	}
	data.WatchBlocked = s.blocked(r.Context(), roleSprites, roleBox)
	s.renderPage(w, r, http.StatusOK, "board", layout{Title: textBoardTitle, CSRF: sess.csrf, Nav: "sprites", Data: data})
}

// sweep asks the keeper to check every watched Sprite's status when the
// owner opens the board (E2), at most once per sweepEvery. It runs past
// the request, which would otherwise cancel it as soon as the page is sent.
func (s *server) sweep() {
	s.sweepMu.Lock()
	now := s.now()
	if !s.lastSweep.IsZero() && now.Sub(s.lastSweep) < sweepEvery {
		s.sweepMu.Unlock()
		return
	}
	s.lastSweep = now
	s.sweepMu.Unlock()
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), sweepTimeout)
		defer cancel()
		s.backend.Sweep(ctx)
	}()
}

// blocked returns why an action needing these connectors can't start, or
// "" when it can. When the checklist itself can't be read, nothing is
// blocked here and the keeper's own checks decide.
func (s *server) blocked(ctx context.Context, roles ...string) string {
	st, err := s.backend.Setup(ctx, false)
	if err != nil {
		return ""
	}
	for _, row := range st.Rows {
		if row.State == view.ConnOK || !slices.Contains(roles, row.Role) {
			continue
		}
		msg := row.Message
		if msg == "" {
			msg = fmt.Sprintf("%s is %s.", row.Name, connLabel(row.State))
		}
		return fmt.Sprintf(textNeedsSetup, msg)
	}
	return ""
}

func (s *server) demoPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	b, err := s.backend.DemoBoard(r.Context())
	if err != nil {
		s.log.ErrorContext(r.Context(), "demo board", "err", err)
		b = view.Board{}
	}
	data := boardData{Board: newDemoFilter().board(b)}
	s.renderPage(w, r, http.StatusOK, "demo", layout{Title: "Live demo", Demo: true, Data: data})
}

type detailData struct {
	Detail  view.Detail
	Standby string
	// ConfirmText is the Step in now dialog's question (PRD 10.5).
	ConfirmText string
	Blocked     string
}

func (s *server) detailPage(w http.ResponseWriter, r *http.Request, sess session) {
	d, err := s.backend.Detail(r.Context(), r.PathValue("name"))
	if err != nil {
		s.pageError(w, r, err)
		return
	}
	standby := d.Standby.Name
	if standby == "" {
		standby = d.Card.Name + "-understudy"
	}
	data := detailData{
		Detail:      d,
		Standby:     standby,
		ConfirmText: copytext.StepInConfirm(d.Card.Name, standby),
		Blocked:     s.blocked(r.Context(), roleSprites, roleBox),
	}
	s.renderPage(w, r, http.StatusOK, "detail", layout{Title: d.Card.Name, CSRF: sess.csrf, Nav: "sprites", Data: data})
}

type incidentData struct {
	Incident    view.Incident
	ReportHTML  template.HTML
	DraftedBy   string
	PostConfirm string
}

func (s *server) incidentPage(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r)
		return
	}
	inc, err := s.backend.Incident(r.Context(), id)
	if err != nil {
		s.pageError(w, r, err)
		return
	}
	s.reports.remember(inc.ReportID, inc.ID)
	reportHTML, err := renderMarkdown(s.markdown, s.policy, inc.ReportMarkdown)
	if err != nil {
		s.pageError(w, r, err)
		return
	}
	user := inc.ForumUser
	if user == "" {
		user = textPostAsYou
	}
	data := incidentData{
		Incident:    inc,
		ReportHTML:  reportHTML,
		DraftedBy:   draftedBy(inc.DraftedBy),
		PostConfirm: fmt.Sprintf(textPostConfirm, user),
	}
	s.renderPage(w, r, http.StatusOK, "incident", layout{Title: fmt.Sprintf(textIncidentTitle, inc.Old), CSRF: sess.csrf, Nav: "sprites", Data: data})
}

// renderMarkdown turns the report draft into HTML. goldmark already
// escapes raw HTML; the UGC policy is the second wall, because the draft
// comes from a language model (PRD 18.1).
func renderMarkdown(md goldmark.Markdown, policy *bluemonday.Policy, src string) (template.HTML, error) {
	var buf strings.Builder
	if err := md.Convert([]byte(src), &buf); err != nil {
		return "", fmt.Errorf("render report: %w", err)
	}
	return template.HTML(policy.Sanitize(buf.String())), nil
}

func draftedBy(by string) string {
	switch strings.ToLower(by) {
	case "ollama":
		return textDraftedByOllama
	case "template":
		return textDraftedByTemplate
	case "":
		return ""
	}
	return fmt.Sprintf(textDraftedByOther, by)
}

type rehearsalData struct {
	Rehearsal view.Rehearsal
	Running   bool
}

func (s *server) rehearsalPage(w http.ResponseWriter, r *http.Request, sess session) {
	id, ok := pathID(r)
	if !ok {
		s.notFound(w, r)
		return
	}
	rh, err := s.backend.Rehearsal(r.Context(), id)
	if err != nil {
		s.pageError(w, r, err)
		return
	}
	data := rehearsalData{Rehearsal: rh, Running: rh.Status == "running"}
	s.renderPage(w, r, http.StatusOK, "rehearsal", layout{Title: fmt.Sprintf(textRehearsalTitle, rh.Sprite), CSRF: sess.csrf, Nav: "sprites", Data: data})
}

type setupRow struct {
	view.ConnectorRow
	OK         bool
	Label      string
	ButtonText string
	ButtonURL  string
}

type setupData struct {
	Setup        view.Setup
	Rows         []setupRow
	Error        string
	TestBlocked  string
	CheckedAtTag template.HTML
}

func connLabel(st view.ConnectorState) string {
	switch st {
	case view.ConnOK:
		return textConnOK
	case view.ConnMissing:
		return textConnMissing
	case view.ConnNotAllowed:
		return textConnNotAllowed
	case view.ConnTestFailed:
		return textConnTestFailed
	case view.ConnOptionalOff:
		return textConnOptional
	}
	return string(st)
}

func (s *server) setupPage(w http.ResponseWriter, r *http.Request, sess session) {
	st, err := s.backend.Setup(r.Context(), r.URL.Query().Get("recheck") == "1")
	data := setupData{Setup: st}
	if err != nil {
		if ue, ok := userError(err); ok {
			data.Error = ue.Message
		} else {
			s.log.ErrorContext(r.Context(), "setup", "err", err)
			data.Error = pageErrorText(textErrInternal)
		}
	}
	for _, row := range st.Rows {
		sr := setupRow{ConnectorRow: row, OK: row.State == view.ConnOK, Label: connLabel(row.State)}
		if row.SetupURL != "" {
			switch row.State {
			case view.ConnMissing, view.ConnOptionalOff:
				sr.ButtonText = fmt.Sprintf(textSetupSetUp, row.Name)
				sr.ButtonURL = row.SetupURL
			case view.ConnNotAllowed, view.ConnTestFailed:
				sr.ButtonText = fmt.Sprintf(textSetupFix, row.Name)
				sr.ButtonURL = row.SetupURL
			}
		}
		data.Rows = append(data.Rows, sr)
		if row.Role == rolePushover && row.State != view.ConnOK {
			data.TestBlocked = fmt.Sprintf(textNeedsSetup, row.Message)
		}
	}
	data.CheckedAtTag = timeTag(st.CheckedAt, "time")
	s.renderPage(w, r, http.StatusOK, "setup", layout{Title: textNavSetup, CSRF: sess.csrf, Nav: "setup", Data: data})
}

type settingsData struct {
	Settings   view.Settings
	BackupLine string
}

func (s *server) settingsPage(w http.ResponseWriter, r *http.Request, sess session) {
	st, err := s.backend.Settings(r.Context())
	if err != nil {
		s.pageError(w, r, err)
		return
	}
	s.renderPage(w, r, http.StatusOK, "settings", layout{Title: textSettings, CSRF: sess.csrf, Nav: "settings", Data: settingsData{Settings: st, BackupLine: keeperBackupLine(st.LastKeeperBackup)}})
}

// keeperBackupLine is the settings screen's last line (PRD 10.10).
func keeperBackupLine(last string) string {
	if last == "" {
		return textKeeperBackupsNone
	}
	return fmt.Sprintf(textKeeperBackups, last)
}
