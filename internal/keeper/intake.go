package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/retention"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

// saveFailingNotifyAfter is how long saves must fail before the phone hears
// about it (10.12).
const saveFailingNotifyAfter = 5 * time.Minute

func (k *Keeper) activeSprite(ctx context.Context, name string) (store.WatchedSprite, error) {
	ws, err := k.Store.WatchedSpriteByName(ctx, name)
	if err != nil {
		return ws, err
	}
	if ws.State == store.StateRetired {
		return ws, store.ErrRetired
	}
	return ws, nil
}

// HelperKey implements view.Helper.
func (k *Keeper) HelperKey(ctx context.Context, sprite string) ([]byte, bool) {
	ws, err := k.activeSprite(ctx, sprite)
	if err != nil || len(ws.HMACKeyEnc) == 0 {
		return nil, false
	}
	key, err := open(k.master, ws.HMACKeyEnc)
	if err != nil {
		k.log.Error("decrypting a helper key failed", "sprite", sprite)
		return nil, false
	}
	return key, true
}

// Heartbeat implements view.Helper (F6, 16.2).
func (k *Keeper) Heartbeat(ctx context.Context, sprite string, body []byte) error {
	ws, err := k.activeSprite(ctx, sprite)
	if err != nil {
		return view.ErrNotFound
	}
	var hb proto.Heartbeat
	if err := json.Unmarshal(body, &hb); err != nil {
		return userErr("bad_heartbeat", 400, "That heartbeat isn't valid JSON.")
	}
	if hb.Sprite != sprite {
		return userErr("wrong_sprite", 400, "The heartbeat names a different Sprite than its signature.")
	}
	if _, err := k.Store.AcceptHeartbeat(ctx, ws.ID, hb); err != nil {
		switch {
		case errors.Is(err, store.ErrHeartbeatReplay), errors.Is(err, store.ErrHeartbeatBootSeq),
			errors.Is(err, store.ErrHeartbeatOldBoot), errors.Is(err, store.ErrHeartbeatNoBoot):
			return userErr("replayed", 409, err.Error())
		}
		return err
	}
	k.hold.heartbeat(ctx)
	statusSeen.Delete(ws.ID)

	switch hb.AlarmValue() {
	case proto.AlarmWritesStalled:
		k.event(ctx, ws, "alarm", fmt.Sprintf("%s's disk stopped finishing writes (pending %s).", ws.Name, copy.Latency(time.Duration(hb.WriteProbe.PendingMs)*time.Millisecond)), hb.WriteProbe)
		k.startEvaluation(ctx, ws, "writes stalled")
	case proto.AlarmMemoryPressure:
		k.event(ctx, ws, "alarm", fmt.Sprintf("%s is almost out of memory (%s available).", ws.Name, copy.Bytes(hb.MemAvailableKB*1000)), nil)
		k.startEvaluation(ctx, ws, "memory pressure")
	case proto.AlarmKeeperUnreachable:
		k.event(ctx, ws, "keeper", fmt.Sprintf("%s's helper couldn't reach the keeper for a while. It's back now.", ws.Name), nil)
	}
	k.kickEvaluation(ws.ID)
	k.publishSprite(ctx, ws.ID)
	return nil
}

// SaveRecorded implements view.Helper.
func (k *Keeper) SaveRecorded(ctx context.Context, sprite string, body []byte) error {
	ws, err := k.activeSprite(ctx, sprite)
	if err != nil {
		return view.ErrNotFound
	}
	var rec proto.SaveRecord
	if err := json.Unmarshal(body, &rec); err != nil {
		return userErr("bad_save", 400, "That save record isn't valid JSON.")
	}
	if rec.Error != "" {
		return k.saveFailed(ctx, ws, rec)
	}
	sv := store.Save{
		SpriteID: ws.ID, Seq: rec.Seq, Kind: rec.Kind, BaseSeq: rec.BaseSeq, StartedAt: rec.StartedAt,
		FinishedAt: rec.FinishedAt, Files: rec.Files, Bytes: rec.Bytes, Parts: rec.Parts,
		Skipped: append(rec.Skipped, rec.Redacted...), Status: retention.Complete,
	}
	if err := k.Store.InsertSave(ctx, sv); err != nil {
		if errors.Is(err, store.ErrExists) {
			return nil
		}
		return err
	}
	plain := fmt.Sprintf("Saved %s changed files (save #%d).", copy.Count(int64(rec.Files)), rec.Seq)
	switch rec.Kind {
	case proto.SaveBase:
		plain = fmt.Sprintf("Saved a full copy of %s: %s files, %s (save #%d).", ws.Name, copy.Count(int64(rec.Files)), copy.Bytes(rec.Bytes), rec.Seq)
	case proto.SaveEmergency:
		plain = fmt.Sprintf("Sent an emergency save of %s changed files (save #%d).", copy.Count(int64(rec.Files)), rec.Seq)
	}
	k.event(ctx, ws, "save", plain, map[string]any{"seq": rec.Seq, "kind": rec.Kind, "redacted": len(rec.Redacted)})
	if len(rec.Redacted) > 0 {
		k.event(ctx, ws, "redacted", fmt.Sprintf("Removed secrets from %d Claude transcripts before saving them. The conversations are kept.", len(rec.Redacted)), nil)
	}
	if ws.State == store.StateAttention {
		k.setState(ctx, ws, store.StateProtected)
	}
	k.afterSave(ctx, ws, rec)
	return nil
}

func (k *Keeper) saveFailed(ctx context.Context, ws store.WatchedSprite, rec proto.SaveRecord) error {
	k.event(ctx, ws, "save_failed", fmt.Sprintf("Saves to Box are failing for %s: %s.", ws.Name, rec.Error), map[string]any{"error": rec.Error})
	// With no good save yet, the clock starts when watching started, so a
	// first save that never succeeds still reaches the owner.
	since := ws.CreatedAt
	var lastGood time.Time
	if last, err := k.Store.LatestCompleteSave(ctx, ws.ID); err == nil {
		since, lastGood = last.FinishedAt, last.FinishedAt
	}
	if k.Now().Sub(since) >= saveFailingNotifyAfter && ws.State != store.StateAttention {
		k.setState(ctx, ws, store.StateAttention)
		k.notify(ctx, copy.NotifySaveFailing, copy.NotifyFacts{Facts: copy.Facts{Sprite: ws.Name, Error: rec.Error, LastGoodSaveAt: lastGood}})
	}
	return nil
}

// EnvManifest implements view.Helper. The helper can't read its own Sprite
// Service definitions, so the keeper adds them from the API here, while the
// Sprite is awake and answering.
func (k *Keeper) EnvManifest(ctx context.Context, sprite string, body []byte) error {
	ws, err := k.activeSprite(ctx, sprite)
	if err != nil {
		return view.ErrNotFound
	}
	var m proto.EnvManifest
	if err := json.Unmarshal(body, &m); err != nil {
		return userErr("bad_manifest", 400, "That environment manifest isn't valid JSON.")
	}
	if svcs, err := k.serviceSpecs(ctx, ws.Name); err == nil {
		m.Services = svcs
	} else if prev, perr := k.Store.LatestEnvManifest(ctx, ws.ID); perr == nil {
		m.Services = prev.Manifest.Services
	}
	if s, err := k.Sprites.Get(ctx, ws.Name); err == nil && s.URLSettings != nil {
		m.URLAuth = s.URLSettings.Auth
		if m.URLAuth != ws.URLAuth {
			_ = k.Store.SetURLAuth(ctx, ws.ID, m.URLAuth)
		}
	}
	prev, _ := k.Store.LatestEnvManifest(ctx, ws.ID)
	// A restarted helper counts from 1 again, so the keeper numbers
	// manifests itself.
	m.Version = prev.Version + 1
	if err := k.Store.InsertEnvManifest(ctx, ws.ID, m); err != nil {
		return err
	}
	if err := k.uploadManifest(ctx, ws, m); err != nil {
		k.log.Warn("uploading the environment manifest to Box", "sprite", ws.Name, "err", err)
	}
	k.afterManifest(ctx, ws, prev.Manifest, m)
	return nil
}

// uploadManifest writes env/manifest-<v>.json to Box (15.2). Rehearsals
// compare repos against it, and it survives a lost keeper.
func (k *Keeper) uploadManifest(ctx context.Context, ws store.WatchedSprite, m proto.EnvManifest) error {
	if k.Box == nil {
		return nil
	}
	cur, err := k.Store.LatestEnvManifest(ctx, ws.ID)
	if err != nil {
		return err
	}
	folder, err := k.spriteFolderPath(ctx, ws.Name, ws.SpriteID)
	if err != nil {
		return err
	}
	id, err := k.Box.EnsureFolderPath(ctx, folder+"/env")
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	_, err = k.Box.Put(ctx, id, fmt.Sprintf("manifest-%06d.json", cur.Version), data)
	return err
}

// serviceSpecs reads a Sprite's services, without Understudy's own.
func (k *Keeper) serviceSpecs(ctx context.Context, name string) ([]proto.ServiceSpec, error) {
	svcs, err := k.Sprites.ListServices(ctx, name)
	if err != nil {
		return nil, err
	}
	out := []proto.ServiceSpec{}
	for _, s := range svcs {
		if s.Name == proto.HelperServiceName {
			continue
		}
		out = append(out, proto.ServiceSpec{Name: s.Name, Cmd: s.Cmd, Args: s.Args, Needs: s.Needs, HTTPPort: s.HTTPPort, Dir: s.Dir, Env: s.Env})
	}
	return out, nil
}
