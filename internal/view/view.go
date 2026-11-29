// Package view holds the data the keeper hands to its screens, the CLI and
// the SSE stream. The web package renders these and never touches the store
// or the network directly, which keeps every screen state testable with
// plain values.
package view

import (
	"context"
	"time"
)

// Badge is the short state label on a card.
type Badge string

const (
	BadgeSettingUp  Badge = "Setting up"
	BadgeProtected  Badge = "Protected"
	BadgeChecking   Badge = "Checking"
	BadgeBusy       Badge = "Busy"
	BadgeNeedsYou   Badge = "Needs you"
	BadgeSteppingIn Badge = "Stepping in"
	BadgeMoved      Badge = "Moved"
	BadgeWaiting    Badge = "Waiting"
	BadgeAttention  Badge = "Attention"
)

// Tone picks the badge colour: green for Protected, amber for attention,
// red only for Frozen (PRD 10).
type Tone string

const (
	ToneCalm    Tone = "calm"
	ToneNeutral Tone = "neutral"
	ToneAmber   Tone = "amber"
	ToneRed     Tone = "red"
)

// CardState is the machine name of a card state in PRD 10.3.
type CardState string

const (
	StateFirstSave       CardState = "first_save"
	StateBuildingStandby CardState = "building_standby"
	StateProtectedAwake  CardState = "protected_awake"
	StateProtectedAsleep CardState = "protected_asleep"
	StateLate            CardState = "late"
	StateBusy            CardState = "busy"
	StateAsking          CardState = "asking"
	StateSteppingIn      CardState = "stepping_in"
	StateSteppedIn       CardState = "stepped_in"
	StatePlatformTrouble CardState = "platform_trouble"
	StateHelperStopped   CardState = "helper_stopped"
	StateSaveFailing     CardState = "save_failing"
	StateStandbyMissing  CardState = "standby_missing"
	StateRehearsalFailed CardState = "rehearsal_failed"
	StateGone            CardState = "gone"
)

// Card is one watched Sprite on the board.
type Card struct {
	Name       string    `json:"name"`
	State      CardState `json:"state"`
	Badge      Badge     `json:"badge"`
	Tone       Tone      `json:"tone"`
	Status     string    `json:"status"`
	Footer     []string  `json:"footer"`
	Attention  bool      `json:"attention"`
	IncidentID int64     `json:"incident_id,omitempty"`
	// Jev is the "Jev: frozen 93% · busy 6% · …" line, when a decision ran.
	Jev     string    `json:"jev,omitempty"`
	Updated time.Time `json:"updated"`
	// Actions shown on the card (Asking shows Step in now / Keep waiting).
	CanStepIn      bool `json:"can_step_in"`
	CanKeepWaiting bool `json:"can_keep_waiting"`
	Demo           bool `json:"-"`
}

// Board is the home screen.
type Board struct {
	Cards []Card `json:"cards"`
	// Banner is shown above the cards, for example when phone
	// notifications are paused after Pushover's monthly limit (E10).
	Banner string `json:"banner,omitempty"`
	// Error is the "can't reach the Sprites API" line.
	Error string `json:"error,omitempty"`
	// ScanMode is set when some folders are checked every 60 s (E21).
	ScanMode bool `json:"scan_mode,omitempty"`
}

// TimelineEntry is one line on the detail screen's live timeline.
type TimelineEntry struct {
	At    time.Time `json:"at"`
	Plain string    `json:"plain"`
	Kind  string    `json:"kind"`
}

// Signal is one chart on the signals panel, always with a text summary.
type Signal struct {
	Name    string      `json:"name"`
	Unit    string      `json:"unit"`
	Summary string      `json:"summary"`
	Points  []float64   `json:"points"`
	Times   []time.Time `json:"times"`
}

// SaveRow is one save in the detail screen's list.
type SaveRow struct {
	Seq     int64     `json:"seq"`
	Kind    string    `json:"kind"`
	Files   int       `json:"files"`
	Bytes   int64     `json:"bytes"`
	At      time.Time `json:"at"`
	BoxLink string    `json:"box_link,omitempty"`
	Status  string    `json:"status"`
}

// SkippedRow is one entry of "Never copied".
type SkippedRow struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// RehearsalRow is one rehearsal in a list.
type RehearsalRow struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	Summary string    `json:"summary"`
	Status  string    `json:"status"`
}

// StandbyInfo is the detail screen's standby panel.
type StandbyInfo struct {
	Name          string    `json:"name"`
	State         string    `json:"state"`
	Packages      int       `json:"packages"`
	LastRefreshed time.Time `json:"last_refreshed"`
}

// SpriteSettings are the per-Sprite options from the picker.
type SpriteSettings struct {
	SaveIntervalS int      `json:"save_interval_s"`
	AutoStepIn    bool     `json:"auto_step_in"`
	SkipPaths     []string `json:"skip_paths"`
	AllowPaths    []string `json:"allow_paths"`
	Rehearse      string   `json:"rehearse"`
}

// Detail is the Sprite detail screen.
type Detail struct {
	Card       Card            `json:"card"`
	Timeline   []TimelineEntry `json:"timeline"`
	Signals    []Signal        `json:"signals"`
	Saves      []SaveRow       `json:"saves"`
	Standby    StandbyInfo     `json:"standby"`
	Rehearsals []RehearsalRow  `json:"rehearsals"`
	Skipped    []SkippedRow    `json:"skipped"`
	Redacted   []SkippedRow    `json:"redacted"`
	Settings   SpriteSettings  `json:"settings"`
	StepIn     *StepIn         `json:"step_in,omitempty"`
}

// StepStatus is a step's state on the stepping-in screen.
type StepStatus string

const (
	StepWaiting StepStatus = "waiting"
	StepDoing   StepStatus = "doing"
	StepDone    StepStatus = "done"
	StepFailed  StepStatus = "failed"
)

// Step is one line of the step list in PRD 10.6.
type Step struct {
	Name     string        `json:"name"`
	Text     string        `json:"text"`
	Status   StepStatus    `json:"status"`
	Duration time.Duration `json:"duration"`
	Detail   string        `json:"detail,omitempty"`
}

// StepIn is the live stepping-in screen.
type StepIn struct {
	ID     int64  `json:"id"`
	Old    string `json:"old"`
	New    string `json:"new"`
	Steps  []Step `json:"steps"`
	Done   bool   `json:"done"`
	Failed bool   `json:"failed"`
	// Message is the success or failure text from PRD 10.6.
	Message string `json:"message"`
	Console string `json:"console"`
	Resume  string `json:"resume"`
	NewURL  string `json:"new_url,omitempty"`
}

// Incident is the incident screen (PRD 10.7).
type Incident struct {
	ID             int64     `json:"id"`
	Old            string    `json:"old"`
	New            string    `json:"new"`
	FrozeAt        time.Time `json:"froze_at"`
	Summary        []string  `json:"summary"`
	CarriedOver    []string  `json:"carried_over"`
	NotCarriedOver []string  `json:"not_carried_over"`
	ReportID       int64     `json:"report_id"`
	ReportMarkdown string    `json:"report_markdown"`
	ReportHTML     string    `json:"-"`
	DraftedBy      string    `json:"drafted_by"`
	PostedURL      string    `json:"posted_url,omitempty"`
	ForumConnected bool      `json:"forum_connected"`
	ForumUser      string    `json:"forum_user,omitempty"`
	OldSpriteNote  string    `json:"old_sprite_note"`
	DestroyCommand string    `json:"destroy_command"`
	StepIn         StepIn    `json:"step_in"`
}

// Difference is one row of a rehearsal's differences table.
type Difference struct {
	Path string `json:"path"`
	What string `json:"what"`
}

// Rehearsal is the rehearsal result screen (PRD 10.8).
type Rehearsal struct {
	ID          int64        `json:"id"`
	Sprite      string       `json:"sprite"`
	Summary     string       `json:"summary"`
	Status      string       `json:"status"`
	Differences []Difference `json:"differences"`
	DeleteHint  string       `json:"delete_hint,omitempty"`
}

// ConnectorState is one row's state on the Setup screen.
type ConnectorState string

const (
	ConnOK          ConnectorState = "ok"
	ConnMissing     ConnectorState = "missing"
	ConnNotAllowed  ConnectorState = "not_allowed"
	ConnTestFailed  ConnectorState = "test_failed"
	ConnOptionalOff ConnectorState = "optional_off"
)

// ConnectorRow is one row on the Setup screen (PRD 10.2).
type ConnectorRow struct {
	Role     string         `json:"role"`
	Name     string         `json:"name"`
	UsedFor  string         `json:"used_for"`
	State    ConnectorState `json:"state"`
	Message  string         `json:"message"`
	SetupURL string         `json:"setup_url,omitempty"`
	Optional bool           `json:"optional"`
}

// Setup is the connector checklist.
type Setup struct {
	Rows           []ConnectorRow `json:"rows"`
	AllGood        bool           `json:"all_good"`
	PushoverKeySet bool           `json:"pushover_key_set"`
	Usage          string         `json:"usage,omitempty"`
	UsageWarning   string         `json:"usage_warning,omitempty"`
	CheckedAt      time.Time      `json:"checked_at"`
}

// OrgSprite is one row in the Watch a Sprite picker.
type OrgSprite struct {
	Name      string    `json:"name"`
	Status    string    `json:"status"`
	Labels    []string  `json:"labels"`
	CreatedAt time.Time `json:"created_at"`
}

// Settings is the settings screen (PRD 10.10).
type Settings struct {
	PushoverKeyMasked   string   `json:"pushover_key_masked"`
	QuietFrom           string   `json:"quiet_from"`
	QuietTo             string   `json:"quiet_to"`
	DefaultSaveInterval int      `json:"default_save_interval_s"`
	NeverCopyDefaults   []string `json:"never_copy_defaults"`
	NeverCopyExtra      []string `json:"never_copy_extra"`
	BoxRoot             string   `json:"box_root"`
	ReportModel         string   `json:"report_model"`
	LastKeeperBackup    string   `json:"last_keeper_backup"`
}

// SettingsUpdate is what the settings form posts. Nil fields are unchanged.
type SettingsUpdate struct {
	PushoverKey         *string  `json:"pushover_key,omitempty"`
	QuietFrom           *string  `json:"quiet_from,omitempty"`
	QuietTo             *string  `json:"quiet_to,omitempty"`
	DefaultSaveInterval *int     `json:"default_save_interval_s,omitempty"`
	NeverCopyExtra      []string `json:"never_copy_extra,omitempty"`
	BoxRoot             *string  `json:"box_root,omitempty"`
}

// WatchRequest is POST /api/v1/sprites.
type WatchRequest struct {
	Name          string   `json:"name"`
	SaveIntervalS int      `json:"save_interval_s"`
	AutoStepIn    bool     `json:"auto_step_in"`
	SkipPaths     []string `json:"skip_paths"`
	Rehearse      string   `json:"rehearse"`
}

// StopRequest is DELETE /api/v1/sprites/{name}.
type StopRequest struct {
	DeleteStandbyConfirm string `json:"delete_standby_confirm,omitempty"`
	DeleteSavesConfirm   string `json:"delete_saves_confirm,omitempty"`
}

// UserError is an error whose message is a plain sentence for the owner.
// Code is the machine code in {"error":{"code":…}}; Status the HTTP status.
type UserError struct {
	Code    string
	Message string
	Status  int
}

func (e *UserError) Error() string { return e.Message }

// Update is one SSE message: the card that changed, a step-in update, a new
// timeline line for a Sprite, or the whole board.
type Update struct {
	Card     *Card          `json:"card,omitempty"`
	StepIn   *StepIn        `json:"step_in,omitempty"`
	Board    *Board         `json:"board,omitempty"`
	Sprite   string         `json:"sprite,omitempty"`
	Timeline *TimelineEntry `json:"timeline,omitempty"`
}

// Report is a drafted support report (GET /api/v1/reports/{id}).
type Report struct {
	ID        int64  `json:"id"`
	StepInID  int64  `json:"stepin_id"`
	Markdown  string `json:"markdown"`
	DraftedBy string `json:"drafted_by"`
	PostedURL string `json:"posted_url,omitempty"`
}

// Backend is everything the screens need from the keeper.
type Backend interface {
	Board(ctx context.Context) (Board, error)
	DemoBoard(ctx context.Context) (Board, error)
	Detail(ctx context.Context, name string) (Detail, error)
	Incident(ctx context.Context, id int64) (Incident, error)
	StepInView(ctx context.Context, id int64) (StepIn, error)
	Rehearsal(ctx context.Context, id int64) (Rehearsal, error)
	Report(ctx context.Context, id int64) (Report, error)
	Setup(ctx context.Context, recheck bool) (Setup, error)
	Settings(ctx context.Context) (Settings, error)
	UpdateSettings(ctx context.Context, u SettingsUpdate) error
	OrgSprites(ctx context.Context) ([]OrgSprite, error)

	Watch(ctx context.Context, req WatchRequest) error
	UpdateSprite(ctx context.Context, name string, s SpriteSettings) error
	StopWatching(ctx context.Context, name string, req StopRequest) error
	StepInNow(ctx context.Context, name, confirm string) (int64, error)
	KeepWaiting(ctx context.Context, name string) error
	StartRehearsal(ctx context.Context, name string) (int64, error)
	TestNotification(ctx context.Context) error
	PostReport(ctx context.Context, reportID int64) (string, error)

	// Subscribe streams updates until ctx ends. demo limits it to Sprites
	// labelled understudy-demo, with nothing else leaked.
	Subscribe(ctx context.Context, demo bool) <-chan Update
	// Sweep runs when the owner opens the board: every watched Sprite's API
	// status is read, and running Sprites with no recent heartbeat are probed
	// (E2).
	Sweep(ctx context.Context)
}

// Helper is the HMAC-authenticated side used by helpers on watched Sprites.
type Helper interface {
	// HelperKey returns the HMAC key for a watched Sprite, or false.
	HelperKey(ctx context.Context, sprite string) ([]byte, bool)
	Heartbeat(ctx context.Context, sprite string, body []byte) error
	SaveRecorded(ctx context.Context, sprite string, body []byte) error
	EnvManifest(ctx context.Context, sprite string, body []byte) error
}

// Auth is the owner sign-in store.
type Auth interface {
	// RedeemLogin consumes a one-time token, returning a new session's raw
	// token and CSRF token. Errors are ErrLinkExpired or ErrLinkUsed.
	RedeemLogin(ctx context.Context, token string) (session, csrf string, err error)
	// Session validates a raw session token and slides its expiry.
	Session(ctx context.Context, session string) (csrf string, ok bool)
	Logout(ctx context.Context, session string) error
}

// Sign-in errors the Auth implementation returns.
var (
	ErrLinkExpired = &UserError{Code: "link_expired", Message: "That sign-in link has expired. Run `understudy login` on the keeper again.", Status: 410}
	ErrLinkUsed    = &UserError{Code: "link_used", Message: "That sign-in link was already used.", Status: 410}
	ErrNotFound    = &UserError{Code: "not_found", Message: "Nothing here. Go to your Sprites.", Status: 404}
	ErrStarting    = &UserError{Code: "starting", Message: "Understudy is waking up (about 2 seconds).", Status: 503}
)
