// Command understudy is the CLI on the keeper Sprite (PRD 10.13):
//
//	understudy login            print a one-time sign-in link
//	understudy status           one line per watched Sprite
//	understudy watch <name>     watch a Sprite (same flow as the board)
//	understudy step-in <name>   move a Sprite to its standby now
//	understudy pushover-user    save your Pushover user key (read from stdin)
//	understudy restore-keeper   restore the newest keeper backup from Box
//	understudy url-public       make this keeper's URL public (install step)
//	understudy version
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/control"
	"github.com/winsznx/understudy/internal/discourse"
	"github.com/winsznx/understudy/internal/jev"
	"github.com/winsznx/understudy/internal/keeper"
	"github.com/winsznx/understudy/internal/ollama"
	"github.com/winsznx/understudy/internal/pushover"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/tasks"
	"github.com/winsznx/understudy/internal/view"
)

var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "understudy:", err)
		os.Exit(1)
	}
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "usage: understudy login | status | watch <name> | step-in <name> | pushover-user < key | restore-keeper | url-public | version")
}

func run(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 {
		usage(out)
		return errors.New("missing command")
	}
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	ctl := control.Dial(cfg.DataDir)
	switch args[0] {
	case "login":
		var r map[string]string
		if err := ctl.Do(ctx, "POST", "/login", nil, &r); err != nil {
			return err
		}
		fmt.Fprintf(out, "Open this link within 10 minutes: %s\n", r["url"])
	case "status":
		var b view.Board
		if err := ctl.Do(ctx, "GET", "/status", nil, &b); err != nil {
			return err
		}
		if len(b.Cards) == 0 {
			fmt.Fprintln(out, "No Sprites watched yet. Pick a Sprite and Understudy will save its files and build a standby for it.")
		}
		for _, c := range b.Cards {
			fmt.Fprintln(out, c.Status)
		}
	case "watch":
		return watch(ctx, ctl, args[1:], out)
	case "step-in":
		return stepIn(ctx, ctl, args[1:], stdin, out)
	case "simulate-freeze":
		if len(args) != 3 || args[2] != "--i-understand-this-is-a-simulated-freeze" {
			return errors.New("usage: understudy simulate-freeze <demo sprite> --i-understand-this-is-a-simulated-freeze")
		}
		if err := ctl.Do(ctx, "POST", "/simulate-freeze", map[string]string{"Name": args[1], "Confirm": args[1]}, nil); err != nil {
			return err
		}
		fmt.Fprintf(out, "Simulated freeze started on %s. Watch the board.\n", args[1])
	case "pushover-user":
		return pushoverUser(ctx, ctl, stdin, out)
	case "restore-keeper":
		return restoreKeeper(ctx, cfg, out)
	case "url-public":
		return urlPublic(ctx, cfg, out)
	case "version":
		fmt.Fprintln(out, version)
	default:
		usage(out)
		return fmt.Errorf("unknown command %q", args[0])
	}
	return nil
}

func watch(ctx context.Context, ctl *control.Client, args []string, out io.Writer) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	every := fs.Int("every", 30, "save every N seconds (15–300)")
	ask := fs.Bool("ask-first", false, "ask before stepping in")
	rehearse := fs.String("rehearse", "daily_if_used", "daily_if_used, weekly or manual")
	var skips multiFlag
	fs.Var(&skips, "skip", "extra folder to skip (repeatable)")
	name, rest := splitName(args)
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if name == "" {
		return errors.New("usage: understudy watch <name>")
	}
	fmt.Fprintf(out, "Watching %s: installing the helper, saving to Box and building its standby…\n", name)
	req := view.WatchRequest{Name: name, SaveIntervalS: *every, AutoStepIn: !*ask, SkipPaths: skips, Rehearse: *rehearse}
	if err := ctl.Do(ctx, "POST", "/watch", req, nil); err != nil {
		return err
	}
	for {
		var b view.Board
		if err := ctl.Do(ctx, "GET", "/status", nil, &b); err != nil {
			return err
		}
		for _, c := range b.Cards {
			if c.Name != name {
				continue
			}
			fmt.Fprintln(out, c.Status)
			if c.Badge == view.BadgeProtected || c.Badge == view.BadgeAttention {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			fmt.Fprintln(out, "Still setting up in the background. Run `understudy status` to check.")
			return nil
		case <-time.After(5 * time.Second):
		}
	}
}

func stepIn(ctx context.Context, ctl *control.Client, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("usage: understudy step-in <name>")
	}
	name := args[0]
	fmt.Fprintf(out, "Move to %s-understudy now? %s will be left as it is. [y/N] ", name, name)
	line, _ := bufio.NewReader(stdin).ReadString('\n')
	if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
		fmt.Fprintln(out, "Nothing moved.")
		return nil
	}
	var r map[string]int64
	if err := ctl.Do(ctx, "POST", "/step-in", map[string]string{"Name": name, "Confirm": name}, &r); err != nil {
		return err
	}
	seen := map[string]bool{}
	for {
		var si view.StepIn
		if err := ctl.Do(ctx, "GET", fmt.Sprintf("/step-ins/%d", r["id"]), nil, &si); err != nil {
			return err
		}
		for _, s := range si.Steps {
			key := s.Name + string(s.Status)
			if s.Status != view.StepWaiting && !seen[key] {
				seen[key] = true
				fmt.Fprintf(out, "[%s] %s\n", s.Status, s.Text)
			}
		}
		if si.Done || si.Failed {
			fmt.Fprintln(out, si.Message)
			if si.Console != "" {
				fmt.Fprintln(out, si.Console)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}
}

// pushoverUser reads the owner's Pushover user key from stdin, so it never
// sits in shell history or the process list, and saves it in Settings.
func pushoverUser(ctx context.Context, ctl *control.Client, stdin io.Reader, out io.Writer) error {
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("pipe the Pushover user key on stdin")
	}
	key := strings.TrimSpace(line)
	if err := ctl.Do(ctx, "PATCH", "/settings", view.SettingsUpdate{PushoverKey: &key}, nil); err != nil {
		return err
	}
	fmt.Fprintln(out, "Saved your Pushover user key.")
	return nil
}

func deps(ctx context.Context, cfg config.Config) (keeper.Deps, error) {
	gw, err := cfg.Gateway(ctx)
	if err != nil {
		fmt.Fprintln(os.Stderr, "connectors:", err)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return keeper.Deps{}, err
	}
	bx := box.New(gw)
	bx.Root = cfg.BoxRoot
	return keeper.Deps{
		Store: st, Gateway: gw, Sprites: sprites.New(gw), Box: bx, Jev: jev.New(gw),
		Ollama: ollama.New(gw), Pushover: pushover.New(gw), Discourse: discourse.New(gw), Tasks: tasks.New(""),
	}, nil
}

func restoreKeeper(ctx context.Context, cfg config.Config, out io.Writer) error {
	d, err := deps(ctx, cfg)
	if err != nil {
		return err
	}
	defer d.Store.Close()
	return keeper.RestoreKeeper(ctx, cfg, d, out)
}

func urlPublic(ctx context.Context, cfg config.Config, out io.Writer) error {
	gw, err := cfg.Gateway(ctx)
	if err != nil {
		return err
	}
	sc := sprites.New(gw)
	s, err := sc.SetURLAuth(ctx, cfg.KeeperName, "public")
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "The keeper's URL is public: %s\n", s.URL)
	return nil
}

// splitName takes the Sprite name from the front: `watch mason --every 60`.
func splitName(args []string) (string, []string) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return "", args
	}
	return args[0], args[1:]
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }
