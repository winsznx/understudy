// Package proto holds the wire types shared by the keeper and the helper:
// heartbeats, save records, save manifests, the save index and the
// environment manifest. Field names match PRD sections 15.4 and 15.5.
package proto

import "time"

const HeartbeatVersion = 1

type Alarm string

const (
	AlarmNone              Alarm = ""
	AlarmWritesStalled     Alarm = "writes_stalled"
	AlarmMemoryPressure    Alarm = "memory_pressure"
	AlarmResumed           Alarm = "resumed"
	AlarmKeeperUnreachable Alarm = "keeper_unreachable"
)

type WriteProbe struct {
	LastMs    int64 `json:"last_ms"`
	PendingMs int64 `json:"pending_ms"`
}

type SaveStatus struct {
	LastSeq      int64      `json:"last_seq"`
	LastAt       *time.Time `json:"last_at,omitempty"`
	PendingFiles int        `json:"pending_files"`
	// Progress is set while a base save is uploading, so the board can show
	// "Saving mason for the first time: 312 of 1,904 files".
	Progress *SaveProgress `json:"progress,omitempty"`
}

// SaveProgress is how far a running save has got.
type SaveProgress struct {
	FilesDone  int   `json:"files_done"`
	FilesTotal int   `json:"files_total"`
	BytesDone  int64 `json:"bytes_done"`
	BytesTotal int64 `json:"bytes_total"`
}

type Heartbeat struct {
	V              int        `json:"v"`
	Sprite         string     `json:"sprite"`
	Seq            int64      `json:"seq"`
	SentAt         time.Time  `json:"sent_at"`
	UptimeS        int64      `json:"uptime_s"`
	MemAvailableKB int64      `json:"mem_available_kb"`
	MemTotalKB     int64      `json:"mem_total_kb"`
	SwapUsedKB     int64      `json:"swap_used_kb"`
	Load1          float64    `json:"load1"`
	CPUPct         float64    `json:"cpu_pct"`
	FileNr         int64      `json:"file_nr"`
	WriteProbe     WriteProbe `json:"write_probe"`
	Save           SaveStatus `json:"save"`
	Sessions       int        `json:"sessions"`
	Helper         string     `json:"helper"`
	StorageDriver  string     `json:"storage_driver"`
	BootID         string     `json:"boot_id"`
	Alarm          *Alarm     `json:"alarm"`
	// WatchScanMode is set when inotify ran out of watches and some folders
	// are rescanned every 60 s instead (E21).
	WatchScanMode bool `json:"watch_scan_mode,omitempty"`
}

// AlarmValue returns the alarm or AlarmNone when the field is null.
func (h Heartbeat) AlarmValue() Alarm {
	if h.Alarm == nil {
		return AlarmNone
	}
	return *h.Alarm
}

type SaveKind string

const (
	SaveBase      SaveKind = "base"
	SaveDelta     SaveKind = "delta"
	SaveEmergency SaveKind = "emergency"
)

// Part is one uploaded object of a save, at most PartSize bytes.
type Part struct {
	BoxFileID string `json:"box_file_id"`
	Name      string `json:"name"`
	Bytes     int64  `json:"bytes"`
	SHA256    string `json:"sha256"`
}

// Skipped records a path that was deliberately not saved, and why. It never
// carries file contents or secret matches.
type Skipped struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// SaveRecord is what the helper reports to the keeper after each save
// (POST /api/v1/saves).
type SaveRecord struct {
	Seq        int64     `json:"seq"`
	Kind       SaveKind  `json:"kind"`
	BaseSeq    int64     `json:"base_seq"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Files      int       `json:"files"`
	Bytes      int64     `json:"bytes"`
	Parts      []Part    `json:"parts"`
	Skipped    []Skipped `json:"skipped"`
	Redacted   []Skipped `json:"redacted,omitempty"`
	// Error is set when this save attempt failed after its retries, so the
	// board can say "Saves to Box are failing" with the provider's words.
	Error string `json:"error,omitempty"`
}

type FileType string

const (
	TypeFile     FileType = "file"
	TypeDir      FileType = "dir"
	TypeSymlink  FileType = "symlink"
	TypeHardlink FileType = "hardlink"
)

// FileEntry describes one path in a save manifest. SHA256 is set for regular
// files only. Link holds the target of a symlink or hardlink.
type FileEntry struct {
	Path   string    `json:"path"`
	Type   FileType  `json:"type"`
	Size   int64     `json:"size"`
	Mode   uint32    `json:"mode"`
	MTime  time.Time `json:"mtime"`
	SHA256 string    `json:"sha256,omitempty"`
	Link   string    `json:"link,omitempty"`
	UID    int       `json:"uid"`
	GID    int       `json:"gid"`
}

// SaveManifest is stored as manifest.json, the first entry of every save's
// tar stream.
type SaveManifest struct {
	Seq               int64       `json:"seq"`
	BaseSeq           int64       `json:"base_seq"`
	Kind              SaveKind    `json:"kind"`
	Sprite            string      `json:"sprite"`
	CreatedAt         time.Time   `json:"created_at"`
	Files             []FileEntry `json:"files"`
	Deletions         []string    `json:"deletions"`
	ChangedDuringSave []string    `json:"changed_during_save"`
	Skipped           []Skipped   `json:"skipped"`
	Redacted          []Skipped   `json:"redacted,omitempty"`
}

// IndexEntry is one save in index.json.
type IndexEntry struct {
	Seq       int64     `json:"seq"`
	Kind      SaveKind  `json:"kind"`
	BaseSeq   int64     `json:"base_seq"`
	CreatedAt time.Time `json:"created_at"`
	Files     int       `json:"files"`
	Bytes     int64     `json:"bytes"`
	Parts     []Part    `json:"parts"`
}

// SaveIndex is index.json in the Sprite's Box folder. A new Box version is
// uploaded after every save.
type SaveIndex struct {
	Sprite    string       `json:"sprite"`
	SpriteID  string       `json:"sprite_id"`
	UpdatedAt time.Time    `json:"updated_at"`
	Saves     []IndexEntry `json:"saves"`
}

type ServiceSpec struct {
	Name     string            `json:"name"`
	Cmd      string            `json:"cmd"`
	Args     []string          `json:"args"`
	Dir      string            `json:"dir,omitempty"`
	Needs    []string          `json:"needs"`
	HTTPPort *int              `json:"http_port,omitempty"`
	Env      map[string]string `json:"env,omitempty"`
}

type RepoState struct {
	Path   string `json:"path"`
	Branch string `json:"branch"`
	Head   string `json:"head"`
	Ahead  int    `json:"ahead"`
	Dirty  int    `json:"dirty"`
	Status string `json:"status_porcelain_sha256,omitempty"`
}

type EnvManifest struct {
	Version        int64             `json:"version"`
	CapturedAt     time.Time         `json:"captured_at"`
	OSRelease      string            `json:"os_release"`
	Arch           string            `json:"arch"`
	AptManual      []string          `json:"apt_manual"`
	NpmGlobal      map[string]string `json:"npm_global"`
	Pipx           []string          `json:"pipx"`
	UvTools        []string          `json:"uv_tools"`
	CargoInstalled []string          `json:"cargo_installed"`
	Services       []ServiceSpec     `json:"services"`
	Crontab        string            `json:"crontab"`
	URLAuth        string            `json:"url_auth"`
	Repos          []RepoState       `json:"repos"`
	Sudo           bool              `json:"sudo"`
}

// Limits and defaults shared by both binaries.
const (
	PartSize            = 45 << 20
	HeartbeatEvery      = 10 * time.Second
	WriteProbeEvery     = 5 * time.Second
	WriteStallAfter     = 10 * time.Second
	ManifestEvery       = 10 * time.Minute
	BaseEveryAwake      = 6 * time.Hour
	BaseAfterDeltaBytes = 1 << 30
	HelperServiceName   = "understudy"
	KeeperServiceName   = "keeper"
)

// Labels Understudy reads and writes.
const (
	LabelKeeper  = "understudy-keeper"
	LabelWatched = "understudy-watched"
	LabelStandby = "understudy-standby"
	LabelFrozen  = "understudy-frozen"
	LabelDemo    = "understudy-demo"
	LabelShared  = "understudy-box"
	DrillPrefix  = "understudy-drill-"
)
