// Package probe measures the Sprite the helper runs on: a timed disk-write
// probe, /proc sampling, memory-pressure detection, the interactive session
// count and the storage driver (PRD F6, F10, 14.3).
//
// Everything that can block on a sick disk runs off the caller's goroutine,
// because a frozen Sprite is exactly the case the probe exists to report.
package probe

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/proto"
)

// Defaults from PRD F6 AC2 and F10 AC1.
const (
	DefaultMemEvery         = time.Second
	DefaultMemPressureFor   = 5 * time.Second
	DefaultMemPressureRatio = 0.03
	DefaultPtsDir           = "/dev/pts"
	ProbeFileName           = "probe"
	ProbeWriteSize          = 4 << 10
)

// Alarm is raised once per episode. PendingMs is set for writes_stalled only.
type Alarm struct {
	Kind      proto.Alarm
	PendingMs int64
	At        time.Time
}

// Config tunes a Probe. Zero values take the PRD defaults.
type Config struct {
	// Home is the helper user's home folder; the probe file lives at
	// <Home>/.understudy/probe.
	Home string
	// ProcRoot is where /proc is mounted. Empty means /proc on Linux and no
	// sampling elsewhere.
	ProcRoot string
	// PtsDir is where pty devices appear. Empty means /dev/pts.
	PtsDir string

	WriteEvery       time.Duration
	StallAfter       time.Duration
	MemEvery         time.Duration
	MemPressureFor   time.Duration
	MemPressureRatio float64
}

// Probe runs the write probe and the memory-pressure watch and serves
// on-demand samples for heartbeats.
type Probe struct {
	cfg    Config
	write  *WriteProbe
	proc   *ProcFS
	alarms chan Alarm
}

// New returns a Probe that does nothing until Run is called.
func New(cfg Config) *Probe {
	if cfg.WriteEvery <= 0 {
		cfg.WriteEvery = proto.WriteProbeEvery
	}
	if cfg.StallAfter <= 0 {
		cfg.StallAfter = proto.WriteStallAfter
	}
	if cfg.MemEvery <= 0 {
		cfg.MemEvery = DefaultMemEvery
	}
	if cfg.MemPressureFor <= 0 {
		cfg.MemPressureFor = DefaultMemPressureFor
	}
	if cfg.MemPressureRatio <= 0 {
		cfg.MemPressureRatio = DefaultMemPressureRatio
	}
	if cfg.ProcRoot == "" {
		cfg.ProcRoot = defaultProcRoot
	}
	if cfg.PtsDir == "" {
		cfg.PtsDir = DefaultPtsDir
	}
	// Buffered so a slow consumer never stalls the probe loops; each kind
	// raises at most one alarm per episode, so a few slots are plenty.
	alarms := make(chan Alarm, 8)
	return &Probe{
		cfg:    cfg,
		write:  newWriteProbe(filepath.Join(cfg.Home, ".understudy", ProbeFileName), cfg.WriteEvery, cfg.StallAfter, alarms),
		proc:   NewProcFS(cfg.ProcRoot),
		alarms: alarms,
	}
}

// Alarms delivers writes_stalled and memory_pressure alarms. If nobody reads
// and the buffer fills, further alarms are dropped rather than blocking.
func (p *Probe) Alarms() <-chan Alarm { return p.alarms }

// WriteStatus reports the write probe's last latency and current pending time.
func (p *Probe) WriteStatus() WriteStatus { return p.write.Status() }

// Sample reads /proc. See ProcFS.Sample.
func (p *Probe) Sample() (Sample, error) { return p.proc.Sample() }

// Sessions counts pty devices in use.
func (p *Probe) Sessions() (int, error) { return CountSessions(p.cfg.PtsDir) }

// Run blocks until ctx is done.
func (p *Probe) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() { p.write.Run(ctx) })
	wg.Go(func() { p.watchMemory(ctx) })
	wg.Wait()
}

func (p *Probe) watchMemory(ctx context.Context) {
	if p.proc.Disabled() {
		return
	}
	det := PressureDetector{Ratio: p.cfg.MemPressureRatio, For: p.cfg.MemPressureFor}
	ticker := time.NewTicker(p.cfg.MemEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			avail, total, err := p.proc.Mem()
			if err != nil {
				continue
			}
			if det.Observe(now, avail, total) {
				send(p.alarms, Alarm{Kind: proto.AlarmMemoryPressure, At: now})
			}
		}
	}
}

func send(ch chan<- Alarm, a Alarm) {
	select {
	case ch <- a:
	default:
	}
}

// PressureDetector reports memory pressure once per episode: MemAvailable
// below Ratio of MemTotal on every observation for at least For.
type PressureDetector struct {
	Ratio float64
	For   time.Duration

	since    time.Time
	low      bool
	reported bool
}

// Observe records one reading and returns true exactly when an episode
// crosses the For threshold. A reading at or above Ratio ends the episode.
func (d *PressureDetector) Observe(now time.Time, availKB, totalKB int64) bool {
	if totalKB <= 0 || float64(availKB) >= d.Ratio*float64(totalKB) {
		d.low, d.reported = false, false
		return false
	}
	if !d.low {
		d.low, d.since = true, now
	}
	if d.reported || now.Sub(d.since) < d.For {
		return false
	}
	d.reported = true
	return true
}

// CountSessions counts the numbered entries of a devpts mount, which are the
// ptys currently allocated. ptmx is the multiplexer, not a session. A missing
// directory counts as zero sessions.
func CountSessions(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	n := 0
	for _, e := range entries {
		if _, err := strconv.ParseUint(e.Name(), 10, 32); err == nil {
			n++
		}
	}
	return n, nil
}

// StorageDriver returns SPRITE_STORAGE_DRIVER, or "unknown" when the platform
// doesn't set it (V-21).
func StorageDriver() string {
	if v := os.Getenv("SPRITE_STORAGE_DRIVER"); v != "" {
		return v
	}
	return "unknown"
}
