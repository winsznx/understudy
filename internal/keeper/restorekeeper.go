package keeper

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/config"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/store"
)

// RestoreKeeper is `understudy restore-keeper` (22.4, F15 AC3): on a fresh
// keeper Sprite it downloads the newest keeper backup from Box, makes a new
// master key, re-keys every helper, re-checks connectors and prints the
// sign-in link. It opens the database itself, so deps.Store must be nil;
// deps needs Gateway, Sprites and Box.
func RestoreKeeper(ctx context.Context, cfg config.Config, deps Deps, out io.Writer) error {
	if deps.Store != nil {
		return errors.New("restore-keeper opens the keeper database itself; call it before opening the store")
	}
	if deps.Gateway == nil || deps.Sprites == nil || deps.Box == nil {
		return errors.New("restore-keeper needs the Sprites API and Box connectors")
	}
	if err := deps.Gateway.Directory().Refresh(ctx, deps.Gateway.HTTP, deps.Gateway.Base); err != nil {
		fmt.Fprintf(out, "Couldn't load the connector list: %v\n", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return err
	}

	root := cfg.BoxRoot
	if root == "" {
		root = box.DefaultRoot
	}
	name, data, err := newestBackup(ctx, deps.Box, "/"+root+"/_keeper")
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Downloaded %s from Box.\n", name)
	if err := installDatabase(cfg.DBPath(), data, out); err != nil {
		return err
	}
	if _, err := RotateMasterKey(cfg.MasterKeyPath()); err != nil {
		return fmt.Errorf("making a new master key: %w", err)
	}
	fmt.Fprintln(out, "Made a new master key.")

	st, err := store.Open(ctx, cfg.DBPath())
	if err != nil {
		return fmt.Errorf("opening the restored database: %w", err)
	}
	defer st.Close()
	deps.Store = st
	k, err := New(cfg, deps, Options{})
	if err != nil {
		return err
	}
	// The cached URL is the old keeper's, and the Pushover user key was
	// sealed under the old master key, which never leaves the old Sprite.
	for _, key := range []string{SettingPublicURL, SettingPushoverUser} {
		if err := st.SetSetting(ctx, key, ""); err != nil {
			return err
		}
	}

	var failures int
	all, err := st.ListWatchedSprites(ctx, false)
	if err != nil {
		return err
	}
	for _, ws := range all {
		if err := k.rekeyHelper(ctx, ws); err != nil {
			failures++
			fmt.Fprintf(out, "Couldn't give %s's helper its new key: %s\n", ws.Name, errText(err))
			continue
		}
		fmt.Fprintf(out, "Gave %s's helper a new key and restarted it.\n", ws.Name)
	}

	if err := deps.Gateway.Directory().Refresh(ctx, deps.Gateway.HTTP, deps.Gateway.Base); err != nil {
		fmt.Fprintf(out, "Couldn't re-check the connectors: %v\n", err)
	}
	for _, role := range gateway.Roles {
		if err := k.requiredReady(role); err != nil {
			fmt.Fprintln(out, missingSentence(role))
		}
	}
	fmt.Fprintln(out, "Enter your Pushover user key again on the Settings screen; it was sealed with the old keeper's master key.")
	link, err := k.LoginURL(ctx)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Open this link within 10 minutes: %s\n", link)
	if failures > 0 {
		return fmt.Errorf("%d helpers still have their old key; run restore-keeper again once those Sprites answer", failures)
	}
	return nil
}

func newestBackup(ctx context.Context, b *box.Client, folder string) (string, []byte, error) {
	dir, err := b.FindPath(ctx, folder)
	if errors.Is(err, box.ErrNotFound) {
		return "", nil, fmt.Errorf("there's no keeper backup in Box at %s", folder)
	}
	if err != nil {
		return "", nil, err
	}
	items, err := b.ListFolder(ctx, dir.ID)
	if err != nil {
		return "", nil, err
	}
	var backups []box.Item
	for _, it := range items {
		if it.Type == box.TypeFile && isBackupName(it.Name) {
			backups = append(backups, it)
		}
	}
	if len(backups) == 0 {
		return "", nil, fmt.Errorf("there's no keeper backup in Box at %s", folder)
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].Name > backups[j].Name })
	rc, err := b.Download(ctx, backups[0].ID)
	if err != nil {
		return "", nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(rc)
	if err != nil {
		return "", nil, err
	}
	return backups[0].Name, data, nil
}

// installDatabase writes the backup as the keeper database. A database
// already there is moved aside rather than overwritten, along with its WAL
// files, so nothing is lost if this was run on the wrong Sprite.
func installDatabase(dbPath string, data []byte, out io.Writer) error {
	if _, err := os.Stat(dbPath); err == nil {
		aside := dbPath + ".before-restore"
		for _, suffix := range []string{"", "-wal", "-shm"} {
			if err := os.Rename(dbPath+suffix, aside+suffix); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		fmt.Fprintf(out, "Moved the existing database to %s.\n", aside)
	}
	tmp := dbPath + ".restoring"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, dbPath)
}

// rekeyHelper gives a helper a new HMAC key sealed under the new master
// key, through its service env, and restarts it.
func (k *Keeper) rekeyHelper(ctx context.Context, ws store.WatchedSprite) error {
	key, err := k.newSealedKey(ctx, ws.ID)
	if err != nil {
		return err
	}
	if ws, err = k.Store.WatchedSprite(ctx, ws.ID); err != nil {
		return err
	}
	if err := k.putHelperService(ctx, ws, key); err != nil {
		return err
	}
	_, err = k.Sprites.RestartService(ctx, ws.Name, proto.HelperServiceName)
	return err
}
