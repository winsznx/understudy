// Command understudy-helper runs on each watched Sprite as the Sprite
// Service "understudy" (PRD 16.3):
//
//	understudy-helper run                 the service: heartbeats, probes, saves
//	understudy-helper save-now            one delta save
//	understudy-helper restore --sprite-dir <box folder> [--until <seq>] [--verify-only] [--verify]
//	understudy-helper manifest            print the environment manifest as JSON
//	understudy-helper rebuild             rebuild skipped folders in the background
//	understudy-helper hold-awake --for 15m   keep this Sprite running (demo simulated freeze)
//	understudy-helper version
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/winsznx/understudy/internal/beat"
	"github.com/winsznx/understudy/internal/envscan"
	"github.com/winsznx/understudy/internal/probe"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/pushover"
	"github.com/winsznx/understudy/internal/saveset"
	"github.com/winsznx/understudy/internal/watch"
)

var version = "dev"

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: understudy-helper run | save-now | restore | manifest | rebuild | version")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(ctx, log)
	case "save-now":
		err = cmdSaveNow(ctx, log)
	case "restore":
		err = cmdRestore(ctx, log, os.Args[2:])
	case "manifest":
		err = cmdManifest(ctx, os.Stdout)
	case "rebuild":
		err = cmdRebuild(ctx, log, os.Args[2:])
	case "hold-awake":
		err = cmdHoldAwake(ctx, log, os.Args[2:])
	case "version":
		fmt.Println(version)
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		log.Error("understudy-helper failed", "cmd", os.Args[1], "err", err)
		fmt.Fprintln(os.Stderr, "understudy-helper:", err)
		os.Exit(1)
	}
}

func newSet(cfg helperConfig) (*saveset.Set, error) {
	return saveset.New(saveset.Config{Home: cfg.Home, NeverCopy: cfg.NeverCopyExtra, SkipPaths: cfg.SkipPaths, AllowPaths: cfg.AllowPaths})
}

type pushoverNotifier struct {
	client *pushover.Client
	user   string
}

func (p pushoverNotifier) Notify(ctx context.Context, n beat.Notification) error {
	if p.user == "" {
		return fmt.Errorf("no Pushover user key")
	}
	_, err := p.client.Send(ctx, pushover.Message{User: p.user, Title: n.Title, Message: n.Message, Priority: n.Priority})
	return err
}

// lowerPriority keeps saves from crowding out the owner's work (E28).
func lowerPriority() {
	_ = syscall.Setpriority(syscall.PRIO_PROCESS, 0, 10)
}

func cmdRun(ctx context.Context, log *slog.Logger) error {
	cfg, err := loadConfig(true)
	if err != nil {
		return err
	}
	lowerPriority()
	gw, bx, err := connect(ctx, cfg.BoxRoot)
	if err != nil {
		return err
	}
	set, err := newSet(cfg)
	if err != nil {
		return err
	}
	kc := &beat.Client{KeeperURL: cfg.KeeperURL, Sprite: cfg.Sprite, Key: cfg.Key}
	sv := newSaver(cfg, set, bx, kc, log)
	for ctx.Err() == nil {
		if err = sv.load(ctx); err == nil {
			break
		}
		log.Warn("loading the save index", "err", err)
		if !sleep(ctx, 15*time.Second) {
			return nil
		}
	}

	pr := probe.New(probe.Config{Home: cfg.Home})
	go pr.Run(ctx)

	w, err := watch.New(watch.Options{Roots: set.Roots(), Skip: watch.SkipFunc(envscan.DefaultSkip), Logger: log})
	if err != nil {
		log.Warn("file watcher unavailable; scanning every save instead", "err", err)
	} else {
		go func() {
			if err := w.Run(ctx); err != nil && ctx.Err() == nil {
				log.Warn("file watcher stopped", "err", err)
			}
		}()
		defer w.Close()
	}

	alarms := make(chan probe.Alarm, 8)
	emergencies := make(chan probe.Alarm, 1)
	go func() {
		for a := range pr.Alarms() {
			select {
			case alarms <- a:
			default:
			}
			select {
			case emergencies <- a:
			default:
			}
		}
	}()

	source := beat.SourceFunc(func() proto.Heartbeat {
		s, _ := pr.Sample()
		ws := pr.WriteStatus()
		sessions, _ := pr.Sessions()
		hb := proto.Heartbeat{
			UptimeS: s.UptimeS, MemAvailableKB: s.MemAvailableKB, MemTotalKB: s.MemTotalKB, SwapUsedKB: s.SwapUsedKB,
			Load1: s.Load1, CPUPct: s.CPUPct, FileNr: s.FileNr,
			WriteProbe:    proto.WriteProbe{LastMs: ws.Last.Milliseconds(), PendingMs: ws.Pending.Milliseconds()},
			Save:          sv.status(),
			Sessions:      sessions,
			StorageDriver: probe.StorageDriver(),
		}
		if w != nil {
			hb.Save.PendingFiles = w.Pending()
			hb.WatchScanMode = w.ScanMode()
		}
		return hb
	})
	loop, err := beat.New(beat.Config{
		Client: kc, Source: source, Helper: version, Alarms: alarms,
		Notifier: pushoverNotifier{client: pushover.New(gw), user: cfg.PushoverUser}, OnlyWithSessions: cfg.OnlySessions, Logger: log,
	})
	if err != nil {
		return err
	}
	go loop.Run(ctx)

	go manifestLoop(ctx, cfg, kc, log)

	tick := time.NewTicker(cfg.SaveInterval)
	defer tick.Stop()
	var rescans <-chan time.Time
	if w != nil {
		rescans = w.Rescans()
	}
	last := time.Now()
	first := true
	for {
		due := first
		emergency := false
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if w == nil {
				due = true
			} else if n := w.Pending(); n > 0 {
				w.Drain()
				due = true
			}
		case <-rescans:
			due = true
		case a := <-emergencies:
			log.Warn("emergency save", "alarm", a.Kind)
			due, emergency = true, true
		}
		sv.flushUnreported(ctx)
		now := time.Now()
		if d := now.Sub(last); d < 2*cfg.SaveInterval {
			sv.awake(d)
		}
		last = now
		if !due {
			continue
		}
		first = false
		if err := sv.save(ctx, emergency); err != nil {
			log.Warn("save", "err", err)
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// manifestLoop sends the environment manifest at start, every 10 minutes,
// and sooner when the package lists change (9.3).
func manifestLoop(ctx context.Context, cfg helperConfig, kc *beat.Client, log *slog.Logger) {
	sc := &envscan.Scanner{Home: cfg.Home}
	var lastHash string
	var version int64
	check := time.NewTicker(2 * time.Minute)
	defer check.Stop()
	lastSent := time.Time{}
	for {
		m, err := sc.Scan(ctx, envscan.Input{Version: version + 1})
		if err != nil {
			log.Info("manifest scan had gaps", "err", err)
		}
		h := manifestHash(m)
		if h != lastHash || time.Since(lastSent) >= proto.ManifestEvery {
			version++
			m.Version = version
			if err := kc.PostEnv(ctx, m); err != nil {
				log.Warn("sending the environment manifest", "err", err)
			} else {
				lastHash, lastSent = h, time.Now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-check.C:
		}
	}
}

func cmdSaveNow(ctx context.Context, log *slog.Logger) error {
	cfg, err := loadConfig(true)
	if err != nil {
		return err
	}
	_, bx, err := connect(ctx, cfg.BoxRoot)
	if err != nil {
		return err
	}
	set, err := newSet(cfg)
	if err != nil {
		return err
	}
	sv := newSaver(cfg, set, bx, &beat.Client{KeeperURL: cfg.KeeperURL, Sprite: cfg.Sprite, Key: cfg.Key}, log)
	if err := sv.load(ctx); err != nil {
		return err
	}
	return sv.save(ctx, false)
}

func cmdManifest(ctx context.Context, out *os.File) error {
	cfg, _ := loadConfig(false)
	m, err := (&envscan.Scanner{Home: cfg.Home}).Scan(ctx, envscan.Input{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "understudy-helper: some fields are empty:", err)
	}
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(m)
}

// manifestHash changes when packages change or any repo's HEAD or working
// tree does, so the keeper's copy is never more than a couple of minutes
// behind a commit. Rehearsals compare restored repos against it.
func manifestHash(m proto.EnvManifest) string {
	h := envscan.PackagesHash(m)
	for _, r := range m.Repos {
		h += "|" + r.Path + "@" + r.Head + "#" + r.Status
	}
	return h
}
