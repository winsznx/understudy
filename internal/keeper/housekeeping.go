package keeper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
	"github.com/winsznx/understudy/internal/store"
)

const (
	housekeepingCheckEvery = 5 * time.Minute
	housekeepingEvery      = time.Hour
	keepBackups            = 48
	backupPrefix           = "state-"
	backupSuffix           = ".sqlite"
	backupTimeLayout       = "2006-01-02T15-04-05Z"
)

func stateMDKey(id int64) string { return fmt.Sprintf("state_md_sha256:%d", id) }

// housekeepingLoop runs hourly while the keeper is awake. The ticker is
// shorter than the hour so a keeper that slept through the hour catches up
// soon after it wakes.
func (k *Keeper) housekeepingLoop(ctx context.Context) {
	t := time.NewTicker(housekeepingCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		if k.housekeepingDue(ctx) {
			k.housekeep(ctx)
		}
	}
}

func (k *Keeper) housekeepingDue(ctx context.Context) bool {
	last := k.ops().last(opHousekeep, 0)
	if last.IsZero() {
		if t, err := time.Parse(time.RFC3339, k.setting(ctx, SettingLastBackup, "")); err == nil {
			last = t
		}
	}
	return last.IsZero() || k.Now().Sub(last) >= housekeepingEvery
}

func (k *Keeper) housekeep(ctx context.Context) {
	if !k.ops().begin(opHousekeep, 0, k.Now()) {
		return
	}
	defer k.ops().end(opHousekeep, 0)
	release := k.hold.acquire(ctx, "housekeeping")
	defer release()

	for what, prune := range map[string]func(context.Context) (int64, error){
		"heartbeats": k.Store.PruneHeartbeats, "login tokens": k.Store.PruneLoginTokens, "sessions": k.Store.PruneWebSessions,
	} {
		if _, err := prune(ctx); err != nil {
			k.log.Warn("pruning "+what, "err", err)
		}
	}
	if err := k.backupKeeper(ctx); err != nil {
		k.log.Warn("keeper backup failed", "err", err)
	}
	all, err := k.Store.ListWatchedSprites(ctx, false)
	if err != nil {
		return
	}
	for _, ws := range all {
		if !watchable(ws.State) {
			continue
		}
		if _, err := k.pruneSaves(ctx, ws); err != nil {
			k.log.Warn("pruning saves", "sprite", ws.Name, "err", err)
		}
		if err := k.writeStateMD(ctx, ws); err != nil {
			k.log.Warn("writing STATE.md", "sprite", ws.Name, "err", err)
		}
	}
}

// backupKeeper uploads a consistent copy of the keeper database to
// /<root>/_keeper/ and keeps the newest 48 (F15 AC1). The master key is
// never part of it, so a backup can't be used to forge heartbeats.
func (k *Keeper) backupKeeper(ctx context.Context) error {
	if k.Box == nil {
		return errors.New("the Box connector isn't set up")
	}
	if err := k.requiredReady(gateway.RoleBox); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(k.cfg.DataDir, "backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "state.sqlite")
	if err := k.Store.Backup(ctx, file); err != nil {
		return err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	folder := "/" + k.BoxRoot(ctx) + "/_keeper"
	folderID, err := k.Box.EnsureFolderPath(ctx, folder)
	if err != nil {
		return err
	}
	now := k.Now()
	if _, err := k.Box.Upload(ctx, folderID, backupPrefix+now.Format(backupTimeLayout)+backupSuffix, data); err != nil {
		return err
	}
	if err := k.Store.SetSetting(ctx, SettingLastBackup, now.Format(time.RFC3339)); err != nil {
		return err
	}
	return k.pruneBackups(ctx, folder, folderID)
}

func isBackupName(name string) bool {
	return strings.HasPrefix(name, backupPrefix) && strings.HasSuffix(name, backupSuffix)
}

func (k *Keeper) pruneBackups(ctx context.Context, folder, folderID string) error {
	items, err := k.Box.ListFolder(ctx, folderID)
	if err != nil {
		return err
	}
	var backups []box.Item
	for _, it := range items {
		if it.Type == box.TypeFile && isBackupName(it.Name) {
			backups = append(backups, it)
		}
	}
	// The UTC timestamp in the name sorts in time order.
	sort.Slice(backups, func(i, j int) bool { return backups[i].Name > backups[j].Name })
	for _, it := range backups[min(len(backups), keepBackups):] {
		if err := k.Box.Delete(ctx, box.TypeFile, it.ID, folder+"/"+it.Name); err != nil && gateway.StatusOf(err) != http.StatusNotFound {
			return err
		}
	}
	return nil
}

// pruneSaves deletes the parts of saves retention.Prune gives up on, and
// marks only the saves whose every part is gone as pruned. Everything else
// in Box is left alone.
func (k *Keeper) pruneSaves(ctx context.Context, ws store.WatchedSprite) (int, error) {
	saves, err := k.Store.RetentionSaves(ctx, ws.ID)
	if err != nil {
		return 0, err
	}
	seqs := retention.Prune(saves)
	if len(seqs) == 0 {
		return 0, nil
	}
	folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
	if err != nil {
		return 0, err
	}
	savesDir := folder + "/saves"
	var pruned []int64
	var firstErr error
	for _, seq := range seqs {
		sv, err := k.Store.Save(ctx, ws.ID, seq)
		if err != nil {
			continue
		}
		if err := k.deleteSaveParts(ctx, savesDir, sv); err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		pruned = append(pruned, seq)
	}
	if err := k.Store.MarkSavesPruned(ctx, ws.ID, pruned); err != nil {
		return 0, err
	}
	if len(pruned) > 0 {
		k.event(ctx, ws, "retention", fmt.Sprintf("Removed %d old saves of %s from Box. The newest two full copies and everything after them are kept.", len(pruned), ws.Name), map[string]any{"seqs": pruned})
	}
	return len(pruned), firstErr
}

func (k *Keeper) deleteSaveParts(ctx context.Context, savesDir string, sv store.Save) error {
	dirs := map[string]bool{}
	for _, p := range sv.Parts {
		if p.Name == "" || strings.Contains(p.Name, "..") {
			return fmt.Errorf("save #%d has a part with an unusable name %q", sv.Seq, p.Name)
		}
		full := savesDir + "/" + p.Name
		id := p.BoxFileID
		if id == "" {
			it, err := k.Box.FindPath(ctx, full)
			if errors.Is(err, box.ErrNotFound) {
				continue
			}
			if err != nil {
				return err
			}
			id = it.ID
		}
		if err := k.Box.Delete(ctx, box.TypeFile, id, full); err != nil && gateway.StatusOf(err) != http.StatusNotFound {
			return err
		}
		if d := path.Dir(p.Name); d != "." {
			dirs[d] = true
		}
	}
	for d := range dirs {
		full := savesDir + "/" + d
		it, err := k.Box.FindPath(ctx, full)
		if errors.Is(err, box.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		if err := k.Box.Delete(ctx, box.TypeFolder, it.ID, full); err != nil && gateway.StatusOf(err) != http.StatusNotFound {
			return err
		}
	}
	return nil
}

// stateMD is the human-readable STATE.md the owner can open in Box even
// during a Fly outage (15.2).
func stateMD(name string, last store.Save, files int, repos []proto.RepoState) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", name)
	fmt.Fprintf(&b, "Last save: %s (save #%d)\n\n", last.FinishedAt.UTC().Format("2006-01-02 15:04:05 UTC"), last.Seq)
	fmt.Fprintf(&b, "Files: %s\n\n", copy.Count(int64(files)))
	b.WriteString("## Repos with unpushed commits\n\n")
	n := 0
	for _, r := range repos {
		if r.Ahead > 0 {
			fmt.Fprintf(&b, "- %s (%s): %d unpushed commits\n", r.Path, r.Branch, r.Ahead)
			n++
		}
	}
	if n == 0 {
		b.WriteString("None.\n")
	}
	return b.String()
}

// writeStateMD uploads STATE.md when its content changed, so Box doesn't
// collect a new version every hour.
func (k *Keeper) writeStateMD(ctx context.Context, ws store.WatchedSprite) error {
	last, err := k.Store.LatestCompleteSave(ctx, ws.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	saves, err := k.Store.ListSaves(ctx, ws.ID)
	if err != nil {
		return err
	}
	files := last.Files
	for _, sv := range saves {
		if sv.Kind == proto.SaveBase && sv.Status == retention.Complete {
			files = sv.Files
		}
	}
	var repos []proto.RepoState
	if m, err := k.Store.LatestEnvManifest(ctx, ws.ID); err == nil {
		repos = m.Manifest.Repos
	}
	body := stateMD(ws.Name, last, files, repos)
	sum := sha256Hex([]byte(body))
	if k.setting(ctx, stateMDKey(ws.ID), "") == sum {
		return nil
	}
	folderID := ws.BoxFolderID
	if folderID == "" {
		folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
		if err != nil {
			return err
		}
		if folderID, err = k.Box.EnsureFolderPath(ctx, folder); err != nil {
			return err
		}
	}
	if _, err := k.Box.Put(ctx, folderID, "STATE.md", []byte(body)); err != nil {
		return err
	}
	return k.Store.SetSetting(ctx, stateMDKey(ws.ID), sum)
}
