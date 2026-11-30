// Command freeze-repro freezes a demo Sprite on purpose, for field trials T1
// and T3. It refuses any Sprite that isn't labelled understudy-demo, and
// needs --i-understand-this-freezes-the-sprite.
//
// Run it on the keeper, which can reach the Sprites API connector:
//
//	freeze-repro run --sprite demo-1 --i-understand-this-freezes-the-sprite
//	freeze-repro run --sprite demo-1 --induced --memory-mb 256 --i-understand-this-freezes-the-sprite
//
// "run" checks the label, optionally sets a low memory limit (T3, labelled
// "induced"), copies this binary to the demo Sprite and starts "stress"
// there in the background.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
)

const confirmFlag = "i-understand-this-freezes-the-sprite"

const remotePath = "/home/sprite/.understudy/freeze-repro"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = cmdRun(os.Args[2:])
	case "stress":
		err = cmdStress(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "freeze-repro:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: freeze-repro run --sprite <name> [--induced --memory-mb N] [--duration 10m] --"+confirmFlag)
	os.Exit(2)
}

// errRefused is returned whenever a guard says no.
var errRefused = errors.New("refused")

// checkTarget enforces both guards: the confirmation flag, and the
// understudy-demo label on the target as reported by the Sprites API.
func checkTarget(confirmed bool, s *sprites.Sprite) error {
	if !confirmed {
		return fmt.Errorf("%w: pass --%s to freeze a Sprite on purpose", errRefused, confirmFlag)
	}
	if s == nil || !s.HasLabel(proto.LabelDemo) {
		name := "<unknown>"
		if s != nil {
			name = s.Name
		}
		return fmt.Errorf("%w: %s isn't labelled %s; the freeze reproduction only runs on demo Sprites", errRefused, name, proto.LabelDemo)
	}
	if s.HasLabel(proto.LabelKeeper) || strings.HasPrefix(s.Name, "understudy-keeper") {
		return fmt.Errorf("%w: %s is a keeper", errRefused, s.Name)
	}
	return nil
}

func cmdRun(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	name := fs.String("sprite", "", "demo Sprite to freeze")
	induced := fs.Bool("induced", false, "set a low memory limit first (trial T3)")
	memoryMB := fs.Int("memory-mb", 256, "memory limit for --induced")
	duration := fs.Duration("duration", 10*time.Minute, "how long the workload runs before stopping on its own")
	confirmed := fs.Bool(confirmFlag, false, "confirm you want to freeze this Sprite")
	_ = fs.Parse(args)
	if *name == "" {
		usage()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	gw, err := cfg.Gateway(ctx)
	if err != nil {
		return fmt.Errorf("connectors: %w", err)
	}
	sc := sprites.New(gw)
	target, err := sc.Get(ctx, *name)
	if err != nil {
		return fmt.Errorf("reading %s: %w", *name, err)
	}
	if err := checkTarget(*confirmed, target); err != nil {
		return err
	}

	arch, err := sc.Exec(ctx, *name, sprites.ExecRequest{Cmd: []string{"uname", "-m"}, Timeout: 20 * time.Second})
	if err != nil {
		return fmt.Errorf("reading %s's architecture: %w", *name, err)
	}
	if want := goarch(strings.TrimSpace(string(arch.Stdout))); want != runtime.GOARCH || runtime.GOOS != "linux" {
		return fmt.Errorf("%s is linux/%s; build freeze-repro with GOOS=linux GOARCH=%s", *name, want, want)
	}

	if *induced {
		fmt.Printf("Setting %s's memory limit to %d MB (induced freeze)…\n", *name, *memoryMB)
		if err := sc.SetResourcesPolicy(ctx, *name, sprites.ResourcesPolicy{Memory: &sprites.MemoryPolicy{LimitMB: *memoryMB}}); err != nil {
			return fmt.Errorf("setting the memory limit: %w", err)
		}
	}

	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		if exe, xerr := os.Executable(); xerr == nil {
			self, err = os.ReadFile(exe)
		}
		if err != nil {
			return fmt.Errorf("reading this binary: %w", err)
		}
	}
	// A paused earlier run may still hold the binary open ("text file
	// busy"), so the copy is staged and renamed into place.
	if _, err := sc.WriteFile(ctx, *name, remotePath+".new", self, 0o755); err != nil {
		return fmt.Errorf("copying freeze-repro to %s: %w", *name, err)
	}
	if _, err := sc.Exec(ctx, *name, sprites.ExecRequest{Cmd: []string{"mv", "-f", remotePath + ".new", remotePath}, Timeout: 20 * time.Second}); err != nil {
		return fmt.Errorf("putting freeze-repro in place on %s: %w", *name, err)
	}

	start := fmt.Sprintf("setsid %s stress --%s --sprite %s --duration %s </dev/null >/dev/null 2>&1 &",
		remotePath, confirmFlag, *name, duration.String())
	if _, err := sc.Exec(ctx, *name, sprites.ExecRequest{Cmd: []string{"bash", "-c", start}, Timeout: 20 * time.Second}); err != nil {
		return fmt.Errorf("starting the workload on %s: %w", *name, err)
	}
	kind := "freeze following the 2026-11-13 forum report"
	if *induced {
		kind = "induced freeze"
	}
	fmt.Printf("Started the %s on %s at %s. Lost writes are countable in ~/proof/seq.log.\n", kind, *name, time.Now().UTC().Format(time.RFC3339))
	return nil
}

func goarch(uname string) string {
	switch uname {
	case "x86_64", "amd64":
		return "amd64"
	case "aarch64", "arm64":
		return "arm64"
	}
	return uname
}

// cmdStress is started by "run" on the demo Sprite after the label check.
// It still demands the confirmation flag, so it can't be started by
// accident, and only runs on Linux, where /proc tells it how much memory
// to take.
func cmdStress(args []string) error {
	fs := flag.NewFlagSet("stress", flag.ExitOnError)
	confirmed := fs.Bool(confirmFlag, false, "confirm you want to freeze this Sprite")
	sprite := fs.String("sprite", "", "name of this Sprite, as checked by run")
	duration := fs.Duration("duration", 10*time.Minute, "how long to run")
	writers := fs.Int("writers", 4, "parallel writers calling fsync in a loop")
	_ = fs.Parse(args)
	if !*confirmed || *sprite == "" {
		return fmt.Errorf("%w: stress is started by `freeze-repro run`, which checks the %s label first", errRefused, proto.LabelDemo)
	}
	if runtime.GOOS != "linux" {
		return fmt.Errorf("%w: stress only runs on a Sprite (linux)", errRefused)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/home/sprite"
	}
	return runStress(context.Background(), stressConfig{
		home:        home,
		writers:     *writers,
		chunk:       1 << 20,
		memStep:     16 << 20,
		memReserve:  8 << 20,
		seqInterval: 100 * time.Millisecond,
		duration:    *duration,
	})
}
