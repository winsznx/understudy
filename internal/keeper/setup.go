package keeper

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
	"github.com/winsznx/understudy/internal/saveset"
	"github.com/winsznx/understudy/internal/sprites"
	"github.com/winsznx/understudy/internal/view"
)

// connectorsDashboard is where connectors are created when the gateway
// list offers no setup_url.
const connectorsDashboard = "https://sprites.dev"

type connectorInfo struct {
	name, usedFor string
	optional      bool
}

var connectorInfos = map[gateway.Role]connectorInfo{
	gateway.RoleSprites:   {"Sprites API", "Watching your Sprites, building standbys and stepping in", false},
	gateway.RoleBox:       {"Box", "Saving your files", false},
	gateway.RoleTypeSafe:  {"TypeSafe (Jev)", "Deciding whether a Sprite is frozen or just busy", false},
	gateway.RoleOllama:    {"Ollama Cloud", "Drafting the report for Fly support", false},
	gateway.RolePushover:  {"Pushover", "Telling you on your phone", false},
	gateway.RoleDiscourse: {"Discourse", "Posting the report to the Fly forum, only when you click", true},
}

// missingSentence is the Setup line for a connector that isn't set up.
func missingSentence(role gateway.Role) string {
	switch role {
	case gateway.RoleSprites:
		return "The Sprites API connector isn't set up. Understudy uses it to watch your Sprites."
	case gateway.RoleBox:
		return "Box isn't connected. Understudy saves your files there."
	case gateway.RoleTypeSafe:
		return "TypeSafe isn't connected. Understudy asks Jev whether a Sprite is frozen or busy."
	case gateway.RoleOllama:
		return "Ollama Cloud isn't connected. Understudy uses it to draft the report for Fly support."
	case gateway.RolePushover:
		return "Pushover isn't connected. Understudy uses it to tell you on your phone."
	case gateway.RoleDiscourse:
		return "Discourse isn't connected. You can still copy the report and post it yourself."
	}
	return ""
}

// testCall makes the one harmless call per connector from F2 AC2.
func (k *Keeper) testCall(ctx context.Context, role gateway.Role) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var err error
	switch role {
	case gateway.RoleSprites:
		_, err = k.Sprites.List(ctx, sprites.ListOptions{MaxResults: 1, Attempts: 1, FirstPageOnly: true})
	case gateway.RoleBox:
		_, err = k.Box.CurrentUser(ctx)
	case gateway.RoleTypeSafe:
		_, err = k.Jev.Models(ctx)
	case gateway.RoleOllama:
		_, err = k.Ollama.Tags(ctx)
	case gateway.RolePushover:
		_, err = k.Pushover.Limits(ctx)
	case gateway.RoleDiscourse:
		_, err = k.Discourse.CurrentUser(ctx)
	}
	return err
}

func failedSentence(role gateway.Role, name string, err error) (view.ConnectorState, string) {
	var ge *gateway.Error
	if errors.As(err, &ge) {
		if ge.Status == http.StatusForbidden && strings.Contains(strings.ToLower(ge.Body), "denies all sprites") {
			return view.ConnNotAllowed, fmt.Sprintf("%s is connected, but its access policy doesn't include this keeper. Add the label `%s` to the policy.", name, policyLabel(role))
		}
		if ge.Status != 0 {
			hint := "Check the API key in the connector."
			if role == gateway.RoleBox || role == gateway.RoleDiscourse {
				hint = "Reconnect it in the Fly dashboard."
			}
			short := name
			if i := strings.Index(short, " ("); i > 0 {
				short = short[:i]
			}
			return view.ConnTestFailed, fmt.Sprintf("%s answered %d %s. %s", short, ge.Status, http.StatusText(ge.Status), hint)
		}
	}
	return view.ConnTestFailed, fmt.Sprintf("%s didn't answer: %v", name, err)
}

func policyLabel(role gateway.Role) string {
	if role == gateway.RoleBox || role == gateway.RolePushover {
		return proto.LabelShared
	}
	return proto.LabelKeeper
}

// Setup implements view.Backend (10.2, F2).
func (k *Keeper) Setup(ctx context.Context, recheck bool) (view.Setup, error) {
	dir := k.Gateway.Directory()
	if recheck || dir.FetchedAt().IsZero() {
		if err := dir.Refresh(ctx, k.Gateway.HTTP, k.Gateway.Base); err != nil {
			k.log.Warn("connector list failed", "err", err)
		}
	}
	conns := dir.All()
	rows := make([]view.ConnectorRow, len(gateway.Roles))
	var wg sync.WaitGroup
	for i, role := range gateway.Roles {
		info := connectorInfos[role]
		row := view.ConnectorRow{Role: string(role), Name: info.name, UsedFor: info.usedFor, Optional: info.optional}
		c, ok := conns[role]
		if role == gateway.RoleSprites && k.Gateway.SpritesToken != "" {
			ok, c.Connected = true, true
		}
		if !ok || !c.Connected {
			row.State, row.Message, row.SetupURL = view.ConnMissing, missingSentence(role), c.SetupURL
			if row.SetupURL == "" {
				// The live list gives no setup_url for available providers.
				row.SetupURL = connectorsDashboard
			}
			if info.optional {
				row.State = view.ConnOptionalOff
			}
			rows[i] = row
			continue
		}
		wg.Add(1)
		go func(i int, role gateway.Role, row view.ConnectorRow) {
			defer wg.Done()
			if err := k.testCall(ctx, role); err != nil {
				row.State, row.Message = failedSentence(role, row.Name, err)
			} else {
				row.State = view.ConnOK
			}
			rows[i] = row
		}(i, role, row)
	}
	wg.Wait()

	s := view.Setup{Rows: rows, AllGood: true, CheckedAt: k.Now(), PushoverKeySet: k.pushoverUser(ctx) != ""}
	for _, r := range rows {
		if !r.Optional && r.State != view.ConnOK {
			s.AllGood = false
		}
	}
	s.Usage, s.UsageWarning = k.usageLine(ctx)
	return s, nil
}

// usageLine reads org usage and plan limits for the Setup screen (E31).
func (k *Keeper) usageLine(ctx context.Context) (string, string) {
	list, err := k.Sprites.List(ctx, sprites.ListOptions{MaxResults: 500, Attempts: 1})
	if err != nil {
		return "", ""
	}
	line := fmt.Sprintf("%d Sprites in your org: %d running, %d warm, %d cold.", len(list.Sprites), list.Running, list.Warm, list.Cold)
	warn := ""
	if list.RunningLimit > 0 && list.Running+1 > list.RunningLimit {
		warn = fmt.Sprintf("Your plan allows %d running Sprites and %d are running. A step-in needs one more.", list.RunningLimit, list.Running)
	}
	return line, warn
}

// requiredReady reports whether a connector can be used right now, for
// F2 AC3: no step that needs a connector starts while it's ✗.
func (k *Keeper) requiredReady(role gateway.Role) error {
	if role == gateway.RoleSprites && k.Gateway.SpritesToken != "" {
		return nil
	}
	c, ok := k.Gateway.Directory().Get(role)
	if !ok || !c.Connected {
		return userErr("connector_missing", 409, missingSentence(role))
	}
	return nil
}

// Settings implements view.Backend (10.10).
func (k *Keeper) Settings(ctx context.Context) (view.Settings, error) {
	interval, _ := strconv.Atoi(k.setting(ctx, SettingDefaultInterval, strconv.Itoa(int(k.cfg.DefaultSaveInterval.Seconds()))))
	var extra []string
	_ = json.Unmarshal([]byte(k.setting(ctx, SettingNeverCopyExtra, "[]")), &extra)
	backup := "Keeper backups: none yet"
	if t, err := time.Parse(time.RFC3339, k.setting(ctx, SettingLastBackup, "")); err == nil {
		backup = "Keeper backups: last backed up to Box " + t.In(k.Location(ctx)).Format("15:04")
	}
	return view.Settings{
		PushoverKeyMasked:   mask(k.pushoverUser(ctx)),
		QuietFrom:           k.setting(ctx, SettingQuietFrom, ""),
		QuietTo:             k.setting(ctx, SettingQuietTo, ""),
		DefaultSaveInterval: interval,
		NeverCopyDefaults:   saveset.NeverCopyDisplay(),
		NeverCopyExtra:      extra,
		BoxRoot:             k.BoxRoot(ctx),
		ReportModel:         k.setting(ctx, SettingReportModel, k.cfg.OllamaModel),
		LastKeeperBackup:    backup,
	}, nil
}

func mask(s string) string {
	if len(s) <= 3 {
		return strings.Repeat("•", len(s))
	}
	return s[:1] + strings.Repeat("•", len(s)-3) + s[len(s)-2:]
}

func validClock(s string) bool {
	_, err := time.Parse("15:04", s)
	return err == nil
}

// UpdateSettings implements view.Backend.
func (k *Keeper) UpdateSettings(ctx context.Context, u view.SettingsUpdate) error {
	if u.PushoverKey != nil {
		key := strings.TrimSpace(*u.PushoverKey)
		if key == "" {
			if err := k.Store.SetSetting(ctx, SettingPushoverUser, ""); err != nil {
				return err
			}
		} else {
			if len(key) != 30 {
				return userErr("bad_user_key", 400, "A Pushover user key is 30 letters and numbers, from pushover.net. It's not the app token.")
			}
			sealed, err := seal(k.master, []byte(key))
			if err != nil {
				return err
			}
			if err := k.Store.SetSetting(ctx, SettingPushoverUser, hex.EncodeToString(sealed)); err != nil {
				return err
			}
		}
	}
	for _, p := range []struct {
		v   *string
		key string
	}{{u.QuietFrom, SettingQuietFrom}, {u.QuietTo, SettingQuietTo}} {
		if p.v == nil {
			continue
		}
		if *p.v != "" && !validClock(*p.v) {
			return userErr("bad_time", 400, "Quiet hours use 24-hour times like 23:00.")
		}
		if err := k.Store.SetSetting(ctx, p.key, *p.v); err != nil {
			return err
		}
	}
	if u.DefaultSaveInterval != nil {
		if *u.DefaultSaveInterval < 15 || *u.DefaultSaveInterval > 300 {
			return userErr("bad_interval", 400, "Save every 15 to 300 seconds.")
		}
		if err := k.Store.SetSetting(ctx, SettingDefaultInterval, strconv.Itoa(*u.DefaultSaveInterval)); err != nil {
			return err
		}
	}
	if u.NeverCopyExtra != nil {
		clean := []string{}
		for _, p := range u.NeverCopyExtra {
			if p = strings.TrimSpace(p); p != "" {
				clean = append(clean, p)
			}
		}
		b, _ := json.Marshal(clean)
		if err := k.Store.SetSetting(ctx, SettingNeverCopyExtra, string(b)); err != nil {
			return err
		}
	}
	if u.BoxRoot != nil {
		root := strings.Trim(strings.TrimSpace(*u.BoxRoot), "/")
		if root == "" || strings.ContainsAny(root, "/\\") {
			return userErr("bad_root", 400, "The Box folder name can't be empty or contain slashes.")
		}
		if root != k.BoxRoot(ctx) {
			// Helpers carry their folder in their service env and saves already
			// live under the old root, so renaming it under them would break
			// restores and retention.
			if watched, err := k.Store.ListWatchedSprites(ctx, false); err == nil && len(watched) > 0 {
				return userErr("root_in_use", 409, "Stop watching every Sprite before changing the Box folder name. Their saves live under the current one.")
			}
			if err := k.Store.SetSetting(ctx, SettingBoxRoot, root); err != nil {
				return err
			}
			if k.Box != nil {
				k.Box.Root = root
			}
		}
	}
	return nil
}

// OrgSprites implements view.Backend: the picker hides watched Sprites,
// standbys and every understudy-* Sprite (9.2, E25).
func (k *Keeper) OrgSprites(ctx context.Context) ([]view.OrgSprite, error) {
	list, err := k.Sprites.List(ctx, sprites.ListOptions{MaxResults: 500})
	if err != nil {
		var ge *gateway.Error
		if errors.As(err, &ge) {
			return nil, userErr("sprites_api", 502, copy.BoardError(ge.Plain()))
		}
		return nil, err
	}
	watched, _ := k.Store.ListWatchedSprites(ctx, false)
	hidden := map[string]bool{k.cfg.KeeperName: true}
	for _, ws := range watched {
		hidden[ws.Name] = true
		if ws.StandbyName != "" {
			hidden[ws.StandbyName] = true
		}
	}
	out := []view.OrgSprite{}
	for _, s := range list.Sprites {
		if hidden[s.Name] || strings.HasPrefix(s.Name, proto.DrillPrefix) || hasAny(s.Labels, proto.LabelStandby, proto.LabelKeeper, proto.LabelWatched) {
			continue
		}
		out = append(out, view.OrgSprite{Name: s.Name, Status: s.Status, Labels: s.Labels, CreatedAt: s.CreatedAt})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func hasAny(labels []string, want ...string) bool {
	for _, l := range labels {
		for _, w := range want {
			if l == w {
				return true
			}
		}
	}
	return false
}
