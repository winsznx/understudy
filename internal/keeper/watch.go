package keeper

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

// Paths on the Sprites Understudy manages. The helper writes restore
// progress and results to files because a detached restore outlives the
// exec call that started it; the keeper polls them through fs/read.
const (
	remoteDir           = "/home/sprite/.understudy"
	restoreProgressPath = remoteDir + "/restore-progress.json"
	restoreResultPath   = remoteDir + "/restore-result.json"
	restoreLogPath      = remoteDir + "/restore.log"
	claudeSessionsDir   = "/home/sprite/.claude/projects"
	codexSessionsDir    = "/home/sprite/.codex/sessions"
)

const (
	execTimeout    = 60 * time.Second
	installTimeout = 10 * time.Minute
)

const keeperSelfRefusal = "The keeper can't watch itself. Its data is backed up to Box hourly."

// opKind names background work that must not run twice at once for the
// same Sprite.
type opKind string

const (
	opStandby   opKind = "standby"
	opRehearsal opKind = "rehearsal"
	opHousekeep opKind = "housekeeping"
)

type opKey struct {
	kind opKind
	id   int64
}

// keeperOps tracks in-flight background work and when it was last tried.
// It lives beside the Keeper rather than in it so this half of the package
// doesn't reach into the struct; it is in memory on purpose, so work left
// "running" by a crash is simply started again.
type keeperOps struct {
	mu      sync.Mutex
	running map[opKey]bool
	lastTry map[opKey]time.Time
}

var opsByKeeper sync.Map

func (k *Keeper) ops() *keeperOps {
	if v, ok := opsByKeeper.Load(k); ok {
		return v.(*keeperOps)
	}
	v, _ := opsByKeeper.LoadOrStore(k, &keeperOps{running: map[opKey]bool{}, lastTry: map[opKey]time.Time{}})
	return v.(*keeperOps)
}

func (o *keeperOps) begin(kind opKind, id int64, at time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	key := opKey{kind, id}
	if o.running[key] {
		return false
	}
	o.running[key] = true
	o.lastTry[key] = at
	return true
}

func (o *keeperOps) end(kind opKind, id int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.running, opKey{kind, id})
}

func (o *keeperOps) busy(kind opKind, id int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.running[opKey{kind, id}]
}

func (o *keeperOps) last(kind opKind, id int64) time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.lastTry[opKey{kind, id}]
}

// errText is the short form of an error for the owner: the provider's
// status and words for API errors, the error itself otherwise.
func errText(err error) string {
	var ge *gateway.Error
	if errors.As(err, &ge) {
		return ge.Plain()
	}
	return err.Error()
}

func clipText(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func jsonString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func cleanList(in []string) []string {
	out := []string{}
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func withLabels(labels []string, drop []string, add ...string) []string {
	out := []string{}
	for _, l := range labels {
		if l != "" && !slices.Contains(drop, l) && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	for _, l := range add {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func hasAll(have []string, want []string) bool {
	for _, w := range want {
		if !slices.Contains(have, w) {
			return false
		}
	}
	return true
}

// remote runs argv on a Sprite and returns its stdout. A missing exit code
// counts as success, because HTTP exec framing is unverified (V-7) and the
// HTTP status already says the command ran.
func (k *Keeper) remote(ctx context.Context, sprite string, timeout time.Duration, argv ...string) (string, error) {
	res, err := k.Sprites.Exec(ctx, sprite, sprites.ExecRequest{Cmd: argv, Timeout: timeout})
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 && res.ExitCode != sprites.ExitUnknown {
		msg := strings.TrimSpace(string(res.Stderr))
		if msg == "" {
			msg = strings.TrimSpace(string(res.Stdout))
		}
		return string(res.Stdout), fmt.Errorf("%s exited with code %d: %s", argv[0], res.ExitCode, clipText(msg, 300))
	}
	return string(res.Stdout), nil
}

func linuxArch(uname string) (string, error) {
	switch strings.TrimSpace(uname) {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	}
	return "", fmt.Errorf("there is no helper build for the architecture %q", strings.TrimSpace(uname))
}

func (k *Keeper) remoteSHA(ctx context.Context, sprite, path string) (string, error) {
	out, err := k.remote(ctx, sprite, execTimeout, "sha256sum", path)
	if err != nil {
		return "", err
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return "", fmt.Errorf("sha256sum printed nothing for %s", path)
	}
	return strings.ToLower(f[0]), nil
}

// installHelper puts the helper build matching the Sprite's architecture
// at proto.HelperPath (E30) and proves the copy is intact (F3 AC2). A copy
// that already matches is left alone, which keeps re-watching cheap.
func (k *Keeper) installHelper(ctx context.Context, sprite string) error {
	out, err := k.remote(ctx, sprite, execTimeout, "uname", "-m")
	if err != nil {
		return fmt.Errorf("reading the architecture: %s", errText(err))
	}
	arch, err := linuxArch(out)
	if err != nil {
		return err
	}
	bin, err := k.HelperBinary(arch)
	if err != nil {
		return err
	}
	want := sha256Hex(bin)
	had, err := k.remoteSHA(ctx, sprite, proto.HelperPath)
	if err == nil && had == want {
		return nil
	}
	upgrading := err == nil
	// A running helper's binary can't be overwritten ("text file busy"), so
	// the new one is written beside it and renamed over it, which is atomic.
	staged := proto.HelperPath + ".new"
	if _, err := k.Sprites.WriteFile(ctx, sprite, staged, bin, 0o755); err != nil {
		return errors.New(errText(err))
	}
	got, err := k.remoteSHA(ctx, sprite, staged)
	if err != nil {
		return fmt.Errorf("checking the helper's SHA-256: %s", errText(err))
	}
	if got != want {
		return fmt.Errorf("the helper's SHA-256 on %s is %s, but the keeper's copy is %s", sprite, got, want)
	}
	if _, err := k.remote(ctx, sprite, execTimeout, "mv", "-f", staged, proto.HelperPath); err != nil {
		return fmt.Errorf("putting the new helper in place: %s", errText(err))
	}
	if upgrading {
		if _, err := k.Sprites.RestartService(ctx, sprite, proto.HelperServiceName); err != nil && !sprites.IsNotFound(err) {
			k.log.Warn("restarting the upgraded helper", "sprite", sprite, "err", err)
		}
	}
	return nil
}

// spriteFolderPath is the Sprite's Box folder, /<root>/<sprite>__<id8>.
func (k *Keeper) spriteFolderPath(ctx context.Context, name, spriteID string) (string, error) {
	leaf, err := box.SpriteFolder(name, spriteID)
	if err != nil {
		return "", err
	}
	return "/" + k.BoxRoot(ctx) + "/" + leaf, nil
}

func (k *Keeper) ensureSpriteFolders(ctx context.Context, folder string) (string, error) {
	id, err := k.Box.EnsureFolderPath(ctx, folder)
	if err != nil {
		return "", err
	}
	for _, sub := range []string{"saves", "env", "incidents"} {
		if _, err := k.Box.EnsureFolderPath(ctx, folder+"/"+sub); err != nil {
			return "", err
		}
	}
	return id, nil
}

// helperEnv is the helper service's environment (internal/proto/env.go).
func (k *Keeper) helperEnv(ctx context.Context, ws store.WatchedSprite, key []byte) (map[string]string, error) {
	folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
	if err != nil {
		return nil, err
	}
	skip, err := json.Marshal(nonNil(ws.SkipPaths))
	if err != nil {
		return nil, err
	}
	allow, err := json.Marshal(nonNil(k.allowPaths(ctx, ws.ID)))
	if err != nil {
		return nil, err
	}
	var extra []string
	if err := json.Unmarshal([]byte(k.setting(ctx, SettingNeverCopyExtra, "[]")), &extra); err != nil {
		extra = nil
	}
	extraJSON, err := json.Marshal(nonNil(extra))
	if err != nil {
		return nil, err
	}
	interval := ws.SaveIntervalS
	if interval == 0 {
		interval = 30
	}
	env := map[string]string{
		proto.EnvSprite:         ws.Name,
		proto.EnvSpriteID:       ws.SpriteID,
		proto.EnvKeeperURL:      strings.TrimRight(k.PublicURL(ctx), "/"),
		proto.EnvHMACKey:        hex.EncodeToString(key),
		proto.EnvBoxRoot:        k.BoxRoot(ctx),
		proto.EnvBoxFolder:      folder,
		proto.EnvSaveInterval:   (time.Duration(interval) * time.Second).String(),
		proto.EnvSkipPaths:      string(skip),
		proto.EnvAllowPaths:     string(allow),
		proto.EnvNeverCopyExtra: string(extraJSON),
	}
	if user := k.pushoverUser(ctx); user != "" {
		env[proto.EnvPushoverUser] = user
	}
	return env, nil
}

func (k *Keeper) putHelperService(ctx context.Context, ws store.WatchedSprite, key []byte) error {
	env, err := k.helperEnv(ctx, ws, key)
	if err != nil {
		return err
	}
	_, err = k.Sprites.PutService(ctx, ws.Name, proto.HelperServiceName, sprites.ServiceRequest{
		Cmd: proto.HelperPath, Args: []string{"run"}, Env: env,
	})
	return err
}

// watchOptions are the owner's choices for a watched Sprite.
type watchOptions struct {
	AutoStepIn    bool
	SaveIntervalS int
	SkipPaths     []string
	AllowPaths    []string
	Rehearse      store.RehearseMode
	// Promote is set when a step-in hands the watch to the Sprite it moved
	// onto. That Sprite is Understudy's own standby, carries the standby
	// label, and can't lose it because labels can only be added (V-5).
	Promote bool
}

func rehearseMode(s string) (store.RehearseMode, error) {
	switch store.RehearseMode(s) {
	case "":
		return store.RehearseDailyIfUsed, nil
	case store.RehearseDailyIfUsed, store.RehearseWeekly, store.RehearseManual:
		return store.RehearseMode(s), nil
	}
	return "", userErr("bad_rehearse", 400, "Pick when to rehearse: daily on days it was used, weekly, or only when you ask.")
}

func validInterval(s int) bool { return s >= 15 && s <= 300 }

// Watch implements view.Backend (9.2, F3).
func (k *Keeper) Watch(ctx context.Context, req view.WatchRequest) error {
	name := strings.TrimSpace(req.Name)
	if name == "" {
		return userErr("bad_request", 400, "Pick a Sprite to watch.")
	}
	if name == k.cfg.KeeperName {
		return userErr("keeper_self", 400, keeperSelfRefusal)
	}
	if err := k.refuseOwnName(ctx, name); err != nil {
		return err
	}
	mode, err := rehearseMode(req.Rehearse)
	if err != nil {
		return err
	}
	interval := req.SaveIntervalS
	if interval == 0 {
		interval = int(k.cfg.DefaultSaveInterval.Seconds())
		if v, err := strconv.Atoi(k.setting(ctx, SettingDefaultInterval, "")); err == nil {
			interval = v
		}
	}
	if !validInterval(interval) {
		return userErr("bad_interval", 400, "Save every 15 to 300 seconds.")
	}
	_, err = k.watchSprite(ctx, name, watchOptions{
		AutoStepIn: req.AutoStepIn, SaveIntervalS: interval, SkipPaths: cleanList(req.SkipPaths), Rehearse: mode,
	})
	return err
}

// refuseOwnName refuses standbys and drills (E25). Demo Sprites such as
// understudy-demo-1 are watched on purpose, so the understudy- prefix alone
// isn't a reason to refuse. The picker hides the rest; this is the API
// refusing as well.
func (k *Keeper) refuseOwnName(ctx context.Context, name string) error {
	refusal := userErr("own_sprite", 400, fmt.Sprintf("%s is one of Understudy's own Sprites (a standby or a rehearsal drill), so it can't be watched.", name))
	if strings.HasPrefix(name, proto.DrillPrefix) {
		return refusal
	}
	all, err := k.Store.ListWatchedSprites(ctx, true)
	if err != nil {
		return err
	}
	for _, ws := range all {
		// A retired Sprite's standby may have taken over and be watched in
		// its own right now, so only live watches count.
		if ws.StandbyName == name && ws.State != store.StateRetired && ws.State != store.StateMoved {
			return refusal
		}
	}
	return nil
}

// watchSprite is the 9.2 flow, shared by Watch and a step-in's watch_new.
// It is idempotent (F3 AC4): on a Sprite that is already watched it only
// repairs what's missing.
func (k *Keeper) watchSprite(ctx context.Context, name string, opts watchOptions) (store.WatchedSprite, error) {
	for _, role := range []gateway.Role{gateway.RoleSprites, gateway.RoleBox} {
		if err := k.requiredReady(role); err != nil {
			return store.WatchedSprite{}, err
		}
	}
	if k.PublicURL(ctx) == "" {
		return store.WatchedSprite{}, userErr("no_public_url", 503, "Understudy doesn't know its own URL yet, so a helper couldn't reach it. Check the Sprites API connector, then try again.")
	}
	existing, err := k.Store.WatchedSpriteByName(ctx, name)
	known := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.WatchedSprite{}, err
	}
	if known {
		switch existing.State {
		case store.StateRetired:
			if k.recentlyMoved(ctx, existing) {
				return existing, userErr("watched_before", 409, fmt.Sprintf("%s stepped in to another Sprite less than a week ago, so its incident is still on the board. Watch the new Sprite instead.", name))
			}
			if err := k.Store.ArchiveName(ctx, existing.ID); err != nil {
				return existing, err
			}
			existing, known = store.WatchedSprite{}, false
		case store.StateMoved:
			return existing, userErr("watched_before", 409, fmt.Sprintf("%s stepped in to another Sprite less than a week ago, so its incident is still on the board. Watch the new Sprite instead.", name))
		case store.StateSteppingIn:
			return existing, userErr("already_running", 409, copy.AlreadyRunning(name))
		}
	}

	s, err := k.Sprites.Get(ctx, name)
	if sprites.IsNotFound(err) {
		return existing, userErr("not_found", 404, fmt.Sprintf("There's no Sprite called %s in your org.", name))
	}
	if err != nil {
		return existing, userErr("sprites_api", 502, copy.BoardError(errText(err)))
	}
	if s.HasLabel(proto.LabelKeeper) {
		return existing, userErr("keeper_self", 400, keeperSelfRefusal)
	}
	if s.HasLabel(proto.LabelStandby) && !opts.Promote {
		return existing, userErr("own_sprite", 400, fmt.Sprintf("%s is one of Understudy's own Sprites (a standby or a rehearsal drill), so it can't be watched.", name))
	}
	if !k.answers(ctx, name) {
		return existing, userErr("not_answering", 409, fmt.Sprintf("%s isn't answering, so Understudy can't install its helper. It can't protect a Sprite that's already frozen.", name))
	}
	svcs, err := k.Sprites.ListServices(ctx, name)
	if err != nil {
		return existing, userErr("sprites_api", 502, copy.BoardError(errText(err)))
	}
	hasService := false
	for _, svc := range svcs {
		if svc.Name == proto.HelperServiceName {
			hasService = true
		}
	}
	if hasService && !known {
		return existing, userErr("service_exists", 409, fmt.Sprintf("%s already has a service named understudy that Understudy didn't create, so Understudy won't replace it. Rename or remove that service, then try again.", name))
	}

	var repaired []string
	if !s.HasLabel(proto.LabelWatched) || !s.HasLabel(proto.LabelShared) {
		if _, err := k.Sprites.AddLabels(ctx, name, proto.LabelWatched, proto.LabelShared); err != nil {
			return existing, userErr("label", 502, fmt.Sprintf("Understudy couldn't add the label understudy-watched to %s: %s. Run `sprite config update --label understudy-watched %s`, then try again.", name, errText(err), name))
		}
		repaired = append(repaired, "labels")
	}
	if opts.Promote && s.HasLabel(proto.LabelStandby) {
		// A standby that took over is now the main Sprite, so its standby
		// label comes off; otherwise the picker and the own-Sprite rule
		// would keep treating it as a standby.
		if _, err := k.Sprites.RemoveLabels(ctx, name, proto.LabelStandby); err != nil {
			k.log.Warn("removing the standby label", "sprite", name, "err", err)
		}
	}
	if err := k.installHelper(ctx, name); err != nil {
		return existing, userErr("helper_install", 502, fmt.Sprintf("Couldn't install the helper on %s: %s.", name, errText(err)))
	}
	folder, err := k.spriteFolderPath(ctx, name, s.ID)
	if err != nil {
		return existing, err
	}
	folderID, err := k.ensureSpriteFolders(ctx, folder)
	if err != nil {
		return existing, userErr("box", 502, fmt.Sprintf("Couldn't create %s's folder in Box: %s.", name, errText(err)))
	}

	ws := existing
	var key []byte
	rekeyed := false
	if known {
		if key, err = open(k.master, ws.HMACKeyEnc); err != nil {
			if key, err = k.newSealedKey(ctx, ws.ID); err != nil {
				return ws, err
			}
			rekeyed = true
		}
	} else {
		if key, err = NewHMACKey(); err != nil {
			return ws, err
		}
		sealed, err := seal(k.master, key)
		if err != nil {
			return ws, err
		}
		urlAuth := ""
		if s.URLSettings != nil {
			urlAuth = s.URLSettings.Auth
		}
		ws, err = k.Store.Watch(ctx, store.NewWatchedSprite{
			Name: name, SpriteID: s.ID, Org: s.Organization,
			Labels:     withLabels(s.Labels, nil, proto.LabelWatched, proto.LabelShared),
			HMACKeyEnc: sealed, URLAuth: urlAuth, AutoStepIn: opts.AutoStepIn,
			SaveIntervalS: opts.SaveIntervalS, SkipPaths: opts.SkipPaths, Rehearse: opts.Rehearse,
		})
		if errors.Is(err, store.ErrExists) {
			return ws, userErr("already_watched", 409, fmt.Sprintf("%s is already being watched.", name))
		}
		if err != nil {
			return ws, err
		}
		if opts.AllowPaths != nil {
			if err := k.Store.SetSetting(ctx, allowPathsKey(ws.ID), jsonString(nonNil(opts.AllowPaths))); err != nil {
				return ws, err
			}
		}
	}
	if ws.BoxFolderID != folderID {
		if err := k.Store.SetBoxFolder(ctx, ws.ID, folderID); err != nil {
			return ws, err
		}
		ws.BoxFolderID = folderID
	}
	if !hasService || rekeyed {
		if err := k.putHelperService(ctx, ws, key); err != nil {
			if !known {
				// The row has no history yet, so removing it lets a retry
				// start clean instead of finding a half-watched Sprite.
				if derr := k.Store.DeleteWatchedSprite(ctx, ws.ID); derr != nil {
					k.log.Warn("removing a failed watch", "sprite", name, "err", derr)
				}
			}
			return ws, userErr("helper_install", 502, fmt.Sprintf("Couldn't install the helper on %s: %s.", name, errText(err)))
		}
		repaired = append(repaired, "helper service")
	}

	if known {
		plain := fmt.Sprintf("Checked %s: nothing was missing.", name)
		if len(repaired) > 0 {
			plain = fmt.Sprintf("Checked %s and repaired: %s.", name, strings.Join(repaired, ", "))
		}
		k.event(ctx, ws, "watch", plain, map[string]any{"repaired": repaired})
	} else {
		k.event(ctx, ws, "watch", fmt.Sprintf("Watching %s. Installed Understudy's helper; it's starting the first full save to Box.", name), map[string]any{"box_folder": folder})
	}
	if k.standbyNeedsBuild(ctx, ws) {
		k.buildStandbyAsync(ctx, ws)
	}
	k.publishBoard(ctx)
	return ws, nil
}

func (k *Keeper) newSealedKey(ctx context.Context, id int64) ([]byte, error) {
	key, err := NewHMACKey()
	if err != nil {
		return nil, err
	}
	sealed, err := seal(k.master, key)
	if err != nil {
		return nil, err
	}
	if err := k.Store.SetHMACKey(ctx, id, sealed); err != nil {
		return nil, err
	}
	return key, nil
}

// standbyNeedsBuild reports whether a watched Sprite has no usable standby.
// It checks existence with a prefix list, because a Get on a sleeping
// standby may wake it (V-17).
func (k *Keeper) standbyNeedsBuild(ctx context.Context, ws store.WatchedSprite) bool {
	switch ws.StandbyState {
	case store.StandbyNone, store.StandbyBroken, "":
		return true
	case store.StandbyBuilding:
		return !k.ops().busy(opStandby, ws.ID)
	}
	if ws.StandbyName == "" {
		return true
	}
	sb, err := k.findSprite(ctx, ws.StandbyName)
	return err == nil && sb == nil
}

// findSprite looks a Sprite up by name without waking it, or returns nil
// when no Sprite has that name.
func (k *Keeper) findSprite(ctx context.Context, name string) (*sprites.Sprite, error) {
	res, err := k.Sprites.List(ctx, sprites.ListOptions{Prefix: name, MaxResults: 50})
	if err != nil {
		return nil, err
	}
	for i := range res.Sprites {
		if res.Sprites[i].Name == name {
			return &res.Sprites[i], nil
		}
	}
	return nil, nil
}

// UpdateSprite implements view.Backend: it saves the per-Sprite options and
// hands them to the helper through its service env.
func (k *Keeper) UpdateSprite(ctx context.Context, name string, set view.SpriteSettings) error {
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return view.ErrNotFound
	}
	mode, err := rehearseMode(set.Rehearse)
	if err != nil {
		return err
	}
	if !validInterval(set.SaveIntervalS) {
		return userErr("bad_interval", 400, "Save every 15 to 300 seconds.")
	}
	if err := k.Store.UpdateSpriteSettings(ctx, ws.ID, store.SpriteSettings{
		AutoStepIn: set.AutoStepIn, SaveIntervalS: set.SaveIntervalS, SkipPaths: cleanList(set.SkipPaths), Rehearse: mode,
	}); err != nil {
		return err
	}
	if err := k.Store.SetSetting(ctx, allowPathsKey(ws.ID), jsonString(cleanList(set.AllowPaths))); err != nil {
		return err
	}
	if ws, err = k.Store.WatchedSprite(ctx, ws.ID); err != nil {
		return err
	}
	k.event(ctx, ws, "settings", fmt.Sprintf("Updated %s's settings.", ws.Name), nil)
	key, err := open(k.master, ws.HMACKeyEnc)
	if err != nil {
		return err
	}
	if err := k.putHelperService(ctx, ws, key); err != nil {
		return userErr("helper_update", 502, fmt.Sprintf("Saved, but Understudy couldn't update the helper on %s: %s. Save again once %s is awake.", ws.Name, errText(err), ws.Name))
	}
	if _, err := k.Sprites.RestartService(ctx, ws.Name, proto.HelperServiceName); err != nil {
		return userErr("helper_update", 502, fmt.Sprintf("Saved, but Understudy couldn't restart the helper on %s: %s. Save again once %s is awake.", ws.Name, errText(err), ws.Name))
	}
	return nil
}

// StopWatching implements view.Backend (9.8, F16). Nothing is deleted
// without a typed confirmation of the exact name, and a standby is never
// deleted by code at all: the sprites client only deletes drills (V-19), so
// the owner is told to delete it.
func (k *Keeper) StopWatching(ctx context.Context, name string, req view.StopRequest) error {
	ws, err := k.activeSprite(ctx, name)
	if err != nil {
		return view.ErrNotFound
	}
	if ws.State == store.StateSteppingIn {
		return userErr("stepping_in", 409, fmt.Sprintf("A step-in for %s is running. Stop watching it once the step-in finishes.", ws.Name))
	}
	standby := standbyName(ws)
	if req.DeleteStandbyConfirm != "" {
		if req.DeleteStandbyConfirm != standby {
			return userErr("confirm_standby", 400, fmt.Sprintf("Type %s exactly to delete the standby.", standby))
		}
		plain := fmt.Sprintf("Understudy never deletes a standby itself. Delete it yourself with `sprite destroy -s %s`, then stop watching %s without deleting the standby.", standby, ws.Name)
		k.event(ctx, ws, "stop_refused", plain, map[string]any{"standby": standby})
		return userErr("standby_delete", 409, plain)
	}
	deleteSaves := false
	if req.DeleteSavesConfirm != "" {
		if req.DeleteSavesConfirm != ws.Name {
			return userErr("confirm_saves", 400, fmt.Sprintf("Type %s exactly to delete its saves from Box.", ws.Name))
		}
		deleteSaves = true
	}

	if err := k.disableHelper(ctx, ws.Name); err != nil && !sprites.IsNotFound(err) {
		k.event(ctx, ws, "stop", fmt.Sprintf("Couldn't stop Understudy's helper on %s: %s. Remove it yourself with `sprite exec -s %s -- sprite-env services delete understudy`.", ws.Name, errText(err), ws.Name), nil)
	} else if err == nil {
		k.event(ctx, ws, "stop", fmt.Sprintf("Stopped Understudy's helper on %s. The API Understudy uses can't delete a service, so an idle placeholder named understudy is left; remove it with `sprite exec -s %s -- sprite-env services delete understudy`.", ws.Name, ws.Name), nil)
	}
	if s, err := k.Sprites.Get(ctx, ws.Name); err == nil && s.HasLabel(proto.LabelWatched) {
		if _, err := k.Sprites.RemoveLabels(ctx, ws.Name, proto.LabelWatched); err != nil {
			k.log.Warn("removing the watched label", "sprite", ws.Name, "err", err)
		}
	}
	if s, err := k.Sprites.Get(ctx, ws.Name); err == nil && s.HasLabel(proto.LabelWatched) {
		cmd := "sprite config update --clear-labels"
		for _, l := range withLabels(s.Labels, []string{proto.LabelWatched}) {
			cmd += " --label " + l
		}
		cmd += " " + ws.Name
		k.event(ctx, ws, "stop", fmt.Sprintf("The Sprites API didn't remove the label understudy-watched from %s. To remove it, run `%s`.", ws.Name, cmd), nil)
	}

	var deleteErr error
	deleted := 0
	if deleteSaves {
		deleted, deleteErr = k.deleteSaves(ctx, ws)
	}
	if err := k.Store.Retire(ctx, ws.ID, 0); err != nil && !errors.Is(err, store.ErrRetired) {
		return err
	}
	switch {
	case deleteErr != nil:
		plain := fmt.Sprintf("Stopped watching %s, but deleting its saves failed after %d items: %s. The rest are still in Box.", ws.Name, deleted, errText(deleteErr))
		k.event(ctx, ws, "stopped", plain, nil)
		k.publishBoard(ctx)
		return userErr("delete_saves", 502, plain)
	case deleteSaves:
		k.event(ctx, ws, "stopped", fmt.Sprintf("Stopped watching %s and deleted its saves from Box.", ws.Name), nil)
	default:
		k.event(ctx, ws, "stopped", fmt.Sprintf("Stopped watching %s. Its saves are kept in Box.", ws.Name), nil)
	}
	k.publishBoard(ctx)
	return nil
}

// disableHelper replaces the helper service with an idle placeholder and
// stops it. The client has no service delete, and a stopped service's
// definition (with its HMAC key in env) would otherwise stay on the Sprite.
func (k *Keeper) disableHelper(ctx context.Context, name string) error {
	if _, err := k.Sprites.PutService(ctx, name, proto.HelperServiceName, sprites.ServiceRequest{
		Cmd: "/usr/bin/sleep", Args: []string{"infinity"},
	}); err != nil {
		return err
	}
	_, err := k.Sprites.StopService(ctx, name, proto.HelperServiceName)
	return err
}

// deleteSaves removes everything inside the Sprite's saves/ folder. The
// folder itself stays, because box.Delete only touches items strictly
// inside saves/.
func (k *Keeper) deleteSaves(ctx context.Context, ws store.WatchedSprite) (int, error) {
	folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
	if err != nil {
		return 0, err
	}
	savesPath := folder + "/saves"
	it, err := k.Box.FindPath(ctx, savesPath)
	if errors.Is(err, box.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	items, err := k.Box.ListFolder(ctx, it.ID)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, item := range items {
		if err := k.Box.Delete(ctx, item.Type, item.ID, savesPath+"/"+item.Name); errors.Is(err, box.ErrUnsupported) {
			return n, fmt.Errorf("the Box connector can't delete files; delete %s in Box yourself", savesPath)
		} else if err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// answers probes a Sprite with exec, giving a cold Sprite the same few
// tries as waking a standby: right after a restore it may be asleep, and
// the first exec can miss while it boots (seen live on 2026-11-30, when
// watching the Sprite that just took over was skipped).
func (k *Keeper) answers(ctx context.Context, name string) bool {
	for try := 0; try < wakeTries; try++ {
		if try > 0 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(wakeRetryAfter):
			}
		}
		if p := k.Sprites.ProbeExec(ctx, name); p.OK {
			return true
		}
	}
	return false
}
