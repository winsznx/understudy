package jev

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// heartbeatsInState is how many recent heartbeats the state carries.
const heartbeatsInState = 6

// Probe is one probe result as Jev sees it.
type Probe struct {
	Kind    string
	OK      bool
	At      time.Time
	Elapsed time.Duration
	Status  int
	// Error is the provider's or transport's text, verbatim.
	Error string
}

// State is everything Jev is told about one evaluation. It holds signals
// only: no file contents, paths or Sprite names (PRD 18.3).
type State struct {
	Now           time.Time
	APIStatus     string
	LastRunningAt *time.Time
	// LastHeartbeat is the keeper's receive time of the newest heartbeat;
	// nil if the helper never sent one.
	LastHeartbeat *time.Time
	// Heartbeats are recent heartbeats, oldest first; the last 6 are used.
	Heartbeats []proto.Heartbeat
	Probes     []Probe
	// OtherSpritesFailing counts other watched Sprites whose probes failed
	// in the last 2 minutes.
	OtherSpritesFailing int
	// KeeperListOK is whether the keeper's own GET /v1/sprites succeeded.
	KeeperListOK    bool
	KeeperListError string
}

type stateHeartbeat struct {
	AgeS        int64   `json:"age_s"`
	MemAvailPct float64 `json:"mem_available_pct"`
	SwapUsedKB  int64   `json:"swap_used_kb"`
	Load1       float64 `json:"load1"`
	CPUPct      float64 `json:"cpu_pct"`
	WriteLastMs int64   `json:"write_last_ms"`
	WritePendMs int64   `json:"write_pending_ms"`
	Alarm       string  `json:"alarm,omitempty"`
}

type stateProbe struct {
	Kind      string `json:"kind"`
	OK        bool   `json:"ok"`
	AgoS      int64  `json:"ago_s"`
	ElapsedMs int64  `json:"elapsed_ms"`
	Status    int    `json:"status,omitempty"`
	Error     string `json:"error,omitempty"`
}

type stateDoc struct {
	APIStatus           string           `json:"api_status"`
	LastRunningAt       string           `json:"last_running_at,omitempty"`
	HeartbeatAgeS       *int64           `json:"heartbeat_age_s"`
	Heartbeats          []stateHeartbeat `json:"last_heartbeats"`
	Probes              []stateProbe     `json:"probes"`
	OtherSpritesFailing int              `json:"other_watched_sprites_failing_2m"`
	KeeperListOK        bool             `json:"keeper_list_sprites_ok"`
	KeeperListError     string           `json:"keeper_list_sprites_error,omitempty"`
	Observations        []string         `json:"observations"`
}

// BuildState renders the "state" string: compact JSON of the signals plus
// plain-language observations, which is what Jev is designed to read.
func BuildState(s State) (string, error) {
	now := s.Now
	if now.IsZero() {
		now = time.Now()
	}
	doc := stateDoc{
		APIStatus:           s.APIStatus,
		OtherSpritesFailing: s.OtherSpritesFailing,
		KeeperListOK:        s.KeeperListOK,
		KeeperListError:     s.KeeperListError,
		Heartbeats:          []stateHeartbeat{},
		Probes:              []stateProbe{},
	}
	if doc.APIStatus == "" {
		doc.APIStatus = "unknown"
	}
	if s.LastRunningAt != nil {
		doc.LastRunningAt = s.LastRunningAt.UTC().Format(time.RFC3339)
	}
	var obs []string
	if s.LastHeartbeat != nil {
		age := int64(now.Sub(*s.LastHeartbeat) / time.Second)
		doc.HeartbeatAgeS = &age
		obs = append(obs, fmt.Sprintf("The last heartbeat arrived %d s ago (they are sent every %d s).", age, int64(proto.HeartbeatEvery/time.Second)))
	} else {
		obs = append(obs, "No heartbeat has ever arrived from this Sprite.")
	}
	hbs := s.Heartbeats
	if len(hbs) > heartbeatsInState {
		hbs = hbs[len(hbs)-heartbeatsInState:]
	}
	for _, h := range hbs {
		sh := stateHeartbeat{
			AgeS:        int64(now.Sub(h.SentAt) / time.Second),
			SwapUsedKB:  h.SwapUsedKB,
			Load1:       h.Load1,
			CPUPct:      h.CPUPct,
			WriteLastMs: h.WriteProbe.LastMs,
			WritePendMs: h.WriteProbe.PendingMs,
			Alarm:       string(h.AlarmValue()),
		}
		if h.MemTotalKB > 0 {
			sh.MemAvailPct = round1(100 * float64(h.MemAvailableKB) / float64(h.MemTotalKB))
		}
		doc.Heartbeats = append(doc.Heartbeats, sh)
	}
	if n := len(hbs); n > 0 {
		last := hbs[n-1]
		if last.WriteProbe.PendingMs > 0 {
			obs = append(obs, fmt.Sprintf("In the last heartbeat a disk write had been pending for %d ms.", last.WriteProbe.PendingMs))
		}
		if a := last.AlarmValue(); a != proto.AlarmNone {
			obs = append(obs, fmt.Sprintf("The last heartbeat raised alarm %q.", a))
		}
	}
	failed := 0
	for _, p := range s.Probes {
		sp := stateProbe{
			Kind:      p.Kind,
			OK:        p.OK,
			ElapsedMs: p.Elapsed.Milliseconds(),
			Status:    p.Status,
			Error:     p.Error,
		}
		if !p.At.IsZero() {
			sp.AgoS = int64(now.Sub(p.At) / time.Second)
		}
		if !p.OK {
			failed++
		}
		doc.Probes = append(doc.Probes, sp)
	}
	obs = append(obs, fmt.Sprintf("%d of %d probes failed.", failed, len(s.Probes)))
	if s.OtherSpritesFailing > 0 {
		obs = append(obs, fmt.Sprintf("%d other watched Sprites had failing probes in the last 2 minutes.", s.OtherSpritesFailing))
	} else {
		obs = append(obs, "No other watched Sprite had failing probes in the last 2 minutes.")
	}
	if s.KeeperListOK {
		obs = append(obs, "The keeper's own list-Sprites call succeeded.")
	} else {
		obs = append(obs, "The keeper's own list-Sprites call failed.")
	}
	doc.Observations = obs
	b, err := json.Marshal(doc)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func round1(f float64) float64 {
	return float64(int64(f*10+0.5)) / 10
}
