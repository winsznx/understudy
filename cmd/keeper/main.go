// Command keeper is Understudy's agent, run as the Sprite Service "keeper"
// on the understudy-keeper Sprite with --http-port 8080.
//
//	keeper               serve the board and watch Sprites
//	keeper --fixtures    serve every screen state from canned values, for
//	                     the end-to-end suite (no connectors needed)
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/control"
	"github.com/winsznx/understudy/internal/discourse"
	"github.com/winsznx/understudy/internal/fixtures"
	"github.com/winsznx/understudy/internal/jev"
	"github.com/winsznx/understudy/internal/keeper"
	"github.com/winsznx/understudy/internal/ollama"
	"github.com/winsznx/understudy/internal/pushover"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/tasks"
	"github.com/winsznx/understudy/internal/web"
	webassets "github.com/winsznx/understudy/web"
)

var version = "dev"

func main() {
	fixturesMode := flag.Bool("fixtures", false, "serve canned screen states for end-to-end tests")
	listen := flag.String("listen", "", "address to listen on (default UNDERSTUDY_LISTEN or :8080)")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	if *fixturesMode {
		err = runFixtures(ctx, log, *listen)
	} else {
		err = runKeeper(ctx, log, *listen)
	}
	if err != nil {
		log.Error("keeper stopped", "err", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, log *slog.Logger, addr string, h http.Handler) error {
	srv := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	log.Info("listening", "addr", addr, "version", version)
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func runFixtures(ctx context.Context, log *slog.Logger, addr string) error {
	if addr == "" {
		addr = "127.0.0.1:18080"
	}
	fx := fixtures.New()
	h, err := web.New(web.Config{
		Backend: fx, Helper: fx, Auth: fx, Templates: webassets.Templates(), Static: webassets.Static(),
		Version: version + "-fixtures", Logger: log,
	})
	if err != nil {
		return err
	}
	fmt.Printf("Fixtures mode. Sign in at http://%s/auth/login?t=%s\n", addr, fixtures.LoginToken)
	return serve(ctx, log, addr, fixtures.Middleware(h))
}

func runKeeper(ctx context.Context, log *slog.Logger, addr string) error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if addr == "" {
		addr = cfg.Listen
	}
	gw, err := cfg.Gateway(ctx)
	if err != nil {
		log.Warn("connector list failed; the Setup screen will show why", "err", err)
	}
	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return err
	}
	defer st.Close()
	bx := box.New(gw)
	bx.Root = cfg.BoxRoot
	jc := jev.New(gw)
	oc := ollama.New(gw)
	oc.Model = cfg.OllamaModel
	k, err := keeper.New(cfg, keeper.Deps{
		Store: st, Gateway: gw, Sprites: sprites.New(gw), Box: bx, Jev: jc, Ollama: oc,
		Pushover: pushover.New(gw), Discourse: discourse.New(gw), Tasks: tasks.New(""),
	}, keeper.Options{Logger: log, Version: version})
	if err != nil {
		return err
	}

	h, err := web.New(web.Config{
		Backend: k, Helper: k, Auth: k, Templates: webassets.Templates(), Static: webassets.Static(),
		Version: version, Logger: log, SecureCookies: true,
	})
	if err != nil {
		return err
	}

	ln, err := control.Listen(cfg.DataDir)
	if err != nil {
		return fmt.Errorf("control socket: %w", err)
	}
	ctl := &http.Server{Handler: control.Handler(k), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := ctl.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("control socket stopped", "err", err)
		}
	}()
	defer ctl.Close()

	go func() {
		if err := k.Run(ctx); err != nil {
			log.Error("keeper loops stopped", "err", err)
		}
	}()
	return serve(ctx, log, addr, h)
}
