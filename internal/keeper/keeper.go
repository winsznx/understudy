// Package keeper is Understudy's agent: it receives heartbeats, decides when
// a watched Sprite is frozen, runs step-ins, rehearsals and standby builds,
// tells the owner, and serves the data behind every screen (view.Backend,
// view.Helper and view.Auth).
package keeper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/discourse"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/jev"
	"github.com/winsznx/understudy/internal/ollama"
	"github.com/winsznx/understudy/internal/pushover"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/tasks"
)

// Settings keys in the setting table.
const (
	SettingPushoverUser     = "pushover_user_key_enc"
	SettingQuietFrom        = "quiet_from"
	SettingQuietTo          = "quiet_to"
	SettingDefaultInterval  = "default_save_interval_s"
	SettingNeverCopyExtra   = "never_copy_extra"
	SettingBoxRoot          = "box_root"
	SettingReportModel      = "report_model"
	SettingLastBackup       = "last_keeper_backup"
	SettingPausedUntil      = "notifications_paused_until"
	SettingTimezone         = "timezone"
	SettingPublicURL        = "public_url"
	SettingLastPlatformNote = "last_platform_notice"
)

// Deps are the clients the keeper talks through.
type Deps struct {
	Store     *store.Store
	Gateway   *gateway.Client
	Sprites   *sprites.Client
	Box       *box.Client
	Jev       *jev.Client
	Ollama    *ollama.Client
	Pushover  *pushover.Client
	Discourse *discourse.Client
	Tasks     *tasks.Client
}

// Keeper is the running agent.
type Keeper struct {
	cfg config.Config
	Deps
	master  []byte
	log     *slog.Logger
	now     func() time.Time
	version string
	broker  *broker
	hold    *holder

	mu    sync.Mutex
	evals map[int64]*evaluation
	// probeFailures records, per watched Sprite, when its API calls last
	// failed, for the "several Sprites at once" platform-trouble rule.
	probeFailures map[int64]time.Time
	listOK        bool
	listError     string
	listAt        time.Time
	work          sync.WaitGroup
}

// Options are optional settings for New.
type Options struct {
	Logger  *slog.Logger
	Now     func() time.Time
	Version string
}

// New loads or creates the master key and returns a keeper.
func New(cfg config.Config, deps Deps, opts Options) (*Keeper, error) {
	if deps.Store == nil || deps.Gateway == nil {
		return nil, errors.New("keeper: store and gateway are required")
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, fmt.Errorf("keeper: data dir: %w", err)
	}
	master, err := LoadOrCreateMasterKey(cfg.MasterKeyPath())
	if err != nil {
		return nil, err
	}
	k := &Keeper{
		cfg:           cfg,
		Deps:          deps,
		master:        master,
		log:           opts.Logger,
		now:           opts.Now,
		version:       opts.Version,
		broker:        newBroker(),
		evals:         map[int64]*evaluation{},
		probeFailures: map[int64]time.Time{},
	}
	if k.log == nil {
		k.log = slog.Default()
	}
	if k.now == nil {
		k.now = time.Now
	}
	k.hold = newHolder(deps.Tasks, k.log)
	return k, nil
}

// Now returns the keeper's clock in UTC.
func (k *Keeper) Now() time.Time { return k.now().UTC() }

// Run starts the keeper's background loops and blocks until ctx ends. It
// resumes any step-in a restart interrupted (E15).
func (k *Keeper) Run(ctx context.Context) error {
	if k.Box != nil {
		k.Box.Root = k.BoxRoot(ctx)
	}
	if err := k.Gateway.Directory().Refresh(ctx, k.Gateway.HTTP, k.Gateway.Base); err != nil {
		k.log.Warn("connector list failed at startup", "err", err)
	}
	k.resumeStepIns(ctx)

	var wg sync.WaitGroup
	loops := []func(context.Context){k.monitorLoop, k.housekeepingLoop, k.notifyLoop, k.hold.loop, k.rehearsalScheduler, k.standbyLoop}
	for _, loop := range loops {
		wg.Add(1)
		go func(f func(context.Context)) {
			defer wg.Done()
			f(ctx)
		}(loop)
	}
	<-ctx.Done()
	wg.Wait()
	k.work.Wait()
	return nil
}

// goWork runs f in the background while holding the keeper awake, so a
// step-in or build is never cut short by the Sprite pausing.
func (k *Keeper) goWork(ctx context.Context, reason string, f func(context.Context)) {
	release := k.hold.acquire(ctx, reason)
	k.work.Add(1)
	go func() {
		defer k.work.Done()
		defer release()
		f(context.WithoutCancel(ctx))
	}()
}

// HelperBinary returns the helper build for a Linux architecture
// ("amd64" or "arm64"), installed next to the keeper.
func (k *Keeper) HelperBinary(arch string) ([]byte, error) {
	candidates := []string{
		filepath.Join(k.cfg.BinDir(), "understudy-helper-linux-"+arch),
		filepath.Join(k.cfg.BinDir(), "linux-"+arch, "understudy-helper"),
	}
	if arch == hostArch() {
		candidates = append(candidates, filepath.Join(k.cfg.BinDir(), "understudy-helper"))
	}
	for _, p := range candidates {
		if b, err := os.ReadFile(p); err == nil {
			return b, nil
		}
	}
	return nil, fmt.Errorf("no helper build for linux/%s in %s", arch, k.cfg.BinDir())
}

func (k *Keeper) setting(ctx context.Context, key, def string) string {
	v, err := k.Store.Setting(ctx, key)
	if err != nil || v == "" {
		return def
	}
	return v
}

// BoxRoot is the Box folder name in use.
func (k *Keeper) BoxRoot(ctx context.Context) string {
	return k.setting(ctx, SettingBoxRoot, k.cfg.BoxRoot)
}

// PublicURL is the keeper's own HTTPS URL, discovered from the Sprites API
// once and cached.
func (k *Keeper) PublicURL(ctx context.Context) string {
	if k.cfg.PublicURL != "" {
		return k.cfg.PublicURL
	}
	if v := k.setting(ctx, SettingPublicURL, ""); v != "" {
		return v
	}
	if k.Sprites == nil {
		return ""
	}
	s, err := k.Sprites.Get(ctx, k.cfg.KeeperName)
	if err != nil || s.URL == "" {
		return ""
	}
	_ = k.Store.SetSetting(ctx, SettingPublicURL, s.URL)
	return s.URL
}

// Location is the owner's time zone for clock times on screens.
func (k *Keeper) Location(ctx context.Context) *time.Location {
	if tz := k.setting(ctx, SettingTimezone, ""); tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	return time.UTC
}
