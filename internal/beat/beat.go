// Package beat sends the helper's signed heartbeats to the keeper, carries
// probe alarms, detects warm resumes and tells the owner when the keeper
// stops answering (PRD F6, 9.9, 15.5, 16.2).
package beat

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/probe"
	"github.com/winsznx/understudy/internal/proto"
)

// Timing from PRD F6 AC3, 9.9 and 16.1.
const (
	ResumeJump            = 5 * time.Second
	ResumeCheckEvery      = time.Second
	KeeperDownAfter       = 60 * time.Second
	KeeperDownNotifyEvery = time.Hour
	// MinGap is the keeper's per-Sprite heartbeat rate limit. Alarm
	// heartbeats wait it out instead of being refused with a 429.
	MinGap = 2 * time.Second
	// notifyTimeout covers a Pushover call through the gateway.
	notifyTimeout = 30 * time.Second
)

// Keeper-down notification copy (PRD 10.12).
const (
	KeeperDownTitle    = "Understudy's keeper isn't answering"
	KeeperDownMessage  = "Your Sprites aren't being watched until it's back."
	KeeperDownPriority = 1
)

// Notification is one phone notification.
type Notification struct {
	Title    string
	Message  string
	Priority int
}

// Notifier reaches the owner without the keeper, through the Pushover
// connector the watched Sprite is allowed to use.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// Source supplies the measurements for the next heartbeat. The loop sets V,
// Sprite, Seq, SentAt, Helper, BootID and Alarm itself and overwrites
// whatever the source put in those fields.
type Source interface {
	Snapshot() proto.Heartbeat
}

// SourceFunc adapts a function to Source.
type SourceFunc func() proto.Heartbeat

// Snapshot calls f.
func (f SourceFunc) Snapshot() proto.Heartbeat { return f() }

// Clock separates wall time from monotonic time, because the gap between
// the two is how a warm resume shows itself: the VM was paused, monotonic
// time stood still, and the wall clock was corrected on wake.
type Clock interface {
	Now() time.Time
	Mono() time.Duration
}

type systemClock struct{ origin time.Time }

func (c systemClock) Now() time.Time      { return time.Now() }
func (c systemClock) Mono() time.Duration { return time.Since(c.origin) }

// SystemClock reads the real clocks.
func SystemClock() Clock { return systemClock{origin: time.Now()} }

// Config wires a Loop. Client and Source are required.
type Config struct {
	Client *Client
	Source Source
	// Helper is the helper's version string, for example "1.0.0+abc1234".
	Helper string
	// Alarms are sent at once, each in its own heartbeat.
	Alarms <-chan probe.Alarm
	// Notifier is told once an hour at most while the keeper is down. Nil
	// disables the alert.
	Notifier Notifier
	// OnlyWithSessions is the V-3 fallback: plain heartbeats are skipped
	// while no pty session and no other exec session exists, so the helper
	// can't be what keeps the Sprite awake. Alarms are always sent.
	OnlyWithSessions bool
	// OtherExecSession reports a non-Understudy exec session. Used only
	// with OnlyWithSessions.
	OtherExecSession func() bool

	Every  time.Duration
	Clock  Clock
	Logger *slog.Logger
}

// Loop is the heartbeat sender. Run owns its state; it is not safe to call
// Run twice.
type Loop struct {
	cfg    Config
	clock  Clock
	log    *slog.Logger
	every  time.Duration
	bootID string

	seq     int64
	pending []probe.Alarm
	// backoff is set by a 429 and holds alarm heartbeats until the next tick.
	backoff bool

	lastAttempt  time.Duration
	attempted    bool
	lastAnswered time.Duration
	failing      bool
	lastNotified time.Duration
	notified     bool

	prevWall time.Time
	prevMono time.Duration

	notifying sync.WaitGroup
}

// New creates a loop with a fresh boot ID. Its first heartbeat carries
// alarm resumed so the keeper accepts seq 1 from this new boot (16.2); the
// helper can't tell a first start from a restart without trusting the disk.
func New(cfg Config) (*Loop, error) {
	if cfg.Client == nil || cfg.Source == nil {
		return nil, errors.New("beat: Client and Source are required")
	}
	id, err := NewBootID()
	if err != nil {
		return nil, err
	}
	l := &Loop{
		cfg:    cfg,
		clock:  cfg.Clock,
		log:    cfg.Logger,
		every:  cfg.Every,
		bootID: id,
	}
	if l.clock == nil {
		l.clock = SystemClock()
	}
	if l.log == nil {
		l.log = slog.New(slog.DiscardHandler)
	}
	if l.every <= 0 {
		l.every = proto.HeartbeatEvery
	}
	l.lastAnswered = l.clock.Mono()
	l.prevWall, l.prevMono = l.clock.Now().Round(0), l.clock.Mono()
	l.queue(probe.Alarm{Kind: proto.AlarmResumed})
	return l, nil
}

// BootID is this process's random UUIDv4.
func (l *Loop) BootID() string { return l.bootID }

// Run sends the first heartbeat at once, then one every interval, until ctx
// is done. It waits for an in-flight keeper-down notification before
// returning.
func (l *Loop) Run(ctx context.Context) {
	defer l.notifying.Wait()
	ticker := time.NewTicker(l.every)
	defer ticker.Stop()
	resume := time.NewTicker(ResumeCheckEvery)
	defer resume.Stop()

	var gap *time.Timer
	var gapC <-chan time.Time
	defer func() {
		if gap != nil {
			gap.Stop()
		}
	}()
	armGap := func(wait time.Duration) {
		if wait <= 0 || gap != nil {
			return
		}
		gap = time.NewTimer(wait)
		gapC = gap.C
	}

	alarms := l.cfg.Alarms
	l.tick(ctx)
	armGap(l.flushAlarms(ctx))
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.tick(ctx)
			armGap(l.flushAlarms(ctx))
		case <-resume.C:
			if l.checkResume() {
				armGap(l.flushAlarms(ctx))
			}
		case a, ok := <-alarms:
			if !ok {
				alarms = nil
				continue
			}
			l.queue(a)
			armGap(l.flushAlarms(ctx))
		case <-gapC:
			gap, gapC = nil, nil
			armGap(l.flushAlarms(ctx))
		}
	}
}

// tick is the regular 10 s slot: one heartbeat, then the keeper-down check.
func (l *Loop) tick(ctx context.Context) {
	l.backoff = false
	l.checkResume()
	snap := l.cfg.Source.Snapshot()
	if len(l.pending) == 0 && l.idle(snap) {
		return
	}
	l.send(ctx, snap)
}

func (l *Loop) idle(snap proto.Heartbeat) bool {
	if !l.cfg.OnlyWithSessions || snap.Sessions > 0 {
		return false
	}
	return l.cfg.OtherExecSession == nil || !l.cfg.OtherExecSession()
}

// flushAlarms sends the next queued alarm if the keeper's rate limit allows
// and returns how long to wait before calling it again (0: nothing to do
// until the next tick or alarm).
func (l *Loop) flushAlarms(ctx context.Context) time.Duration {
	if len(l.pending) == 0 || l.backoff {
		return 0
	}
	if l.attempted {
		if since := l.clock.Mono() - l.lastAttempt; since < MinGap {
			return MinGap - since
		}
	}
	l.send(ctx, l.cfg.Source.Snapshot())
	if len(l.pending) == 0 || l.backoff || l.failing {
		return 0
	}
	return MinGap
}

// checkResume queues alarm resumed when wall and monotonic time disagree by
// more than ResumeJump since the last check.
func (l *Loop) checkResume() bool {
	wall, mono := l.clock.Now().Round(0), l.clock.Mono()
	drift := wall.Sub(l.prevWall) - (mono - l.prevMono)
	l.prevWall, l.prevMono = wall, mono
	if drift < 0 {
		drift = -drift
	}
	if drift <= ResumeJump {
		return false
	}
	l.log.Info("warm resume detected", "drift", drift)
	l.queue(probe.Alarm{Kind: proto.AlarmResumed, At: wall})
	return true
}

// queue keeps at most one alarm of each kind, so a long keeper outage can't
// grow the queue. A newer writes_stalled keeps the longer pending time.
func (l *Loop) queue(a probe.Alarm) {
	for i := range l.pending {
		if l.pending[i].Kind == a.Kind {
			l.pending[i].PendingMs = max(l.pending[i].PendingMs, a.PendingMs)
			return
		}
	}
	l.pending = append(l.pending, a)
}

func (l *Loop) send(ctx context.Context, hb proto.Heartbeat) {
	now := l.clock.Now()
	l.seq++
	hb.V = proto.HeartbeatVersion
	hb.Sprite = l.cfg.Client.Sprite
	hb.Seq = l.seq
	hb.SentAt = now.UTC()
	hb.Helper = l.cfg.Helper
	hb.BootID = l.bootID
	hb.Alarm = nil
	if len(l.pending) > 0 {
		a := l.pending[0]
		kind := a.Kind
		hb.Alarm = &kind
		hb.WriteProbe.PendingMs = max(hb.WriteProbe.PendingMs, a.PendingMs)
	}

	err := l.cfg.Client.PostHeartbeat(ctx, hb)
	mono := l.clock.Mono()
	l.lastAttempt, l.attempted = mono, true
	switch {
	case err == nil:
		if hb.Alarm != nil {
			l.pending = l.pending[1:]
		}
		l.answered(mono)
	case errors.Is(err, ErrRateLimited):
		// The keeper is alive and asking for less; that is not an outage.
		l.backoff = true
		l.answered(mono)
	default:
		if !l.failing {
			l.log.Warn("keeper not accepting heartbeats", "err", err)
		}
		l.failing = true
		l.checkKeeperDown(ctx, mono)
	}
}

func (l *Loop) answered(mono time.Duration) {
	if l.failing {
		l.log.Info("keeper accepting heartbeats again")
	}
	l.failing = false
	l.lastAnswered = mono
}

func (l *Loop) checkKeeperDown(ctx context.Context, mono time.Duration) {
	if !l.failing || mono-l.lastAnswered < KeeperDownAfter {
		return
	}
	if l.notified && mono-l.lastNotified < KeeperDownNotifyEvery {
		return
	}
	l.notified, l.lastNotified = true, mono
	// The keeper learns what happened from the next heartbeat it accepts.
	l.queue(probe.Alarm{Kind: proto.AlarmKeeperUnreachable, At: l.clock.Now()})
	if l.cfg.Notifier == nil {
		return
	}
	l.notifying.Go(func() {
		ctx, cancel := context.WithTimeout(ctx, notifyTimeout)
		defer cancel()
		err := l.cfg.Notifier.Notify(ctx, Notification{
			Title:    KeeperDownTitle,
			Message:  KeeperDownMessage,
			Priority: KeeperDownPriority,
		})
		if err != nil {
			l.log.Warn("keeper-down notification failed", "err", err)
		}
	})
}

// NewBootID returns a random RFC 9562 version 4 UUID.
func NewBootID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("boot id: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
