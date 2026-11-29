package keeper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/decide"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/ollama"
	"github.com/winsznx/understudy/internal/report"
	"github.com/winsznx/understudy/internal/store"
	"github.com/winsznx/understudy/internal/view"
)

const incidentTimelineWindow = 15 * time.Minute

// draftReport drafts the support report for a step-in once, stores it, and
// uploads INCIDENT.md to the old Sprite's incidents folder in Box (F12).
func (k *Keeper) draftReport(ctx context.Context, old store.WatchedSprite, id int64, target string) (string, error) {
	st, err := k.Store.StepIn(ctx, id)
	if err != nil {
		return "", err
	}
	rep, err := k.Store.ReportForStepIn(ctx, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		inc := k.buildIncident(ctx, old, st, target)
		rep = k.writeReport(ctx, inc)
		rep.StepInID = id
		if rep.ID, err = k.Store.InsertReport(ctx, rep); err != nil {
			return "", err
		}
	case err != nil:
		return "", err
	}
	path, err := k.uploadIncident(ctx, old, st, rep.Markdown)
	if err != nil {
		return "", fmt.Errorf("the report is drafted, but uploading INCIDENT.md to Box failed: %s", errText(err))
	}
	return jsonString(map[string]any{"report_id": rep.ID, "drafted_by": rep.DraftedBy, "box_path": path}), nil
}

// writeReport asks Ollama Cloud for the draft and validates it, or uses
// the template when Ollama isn't connected, fails or takes over 30 s
// (F12 AC3, E9).
func (k *Keeper) writeReport(ctx context.Context, inc report.Incident) store.Report {
	template := store.Report{Markdown: report.Template(inc), DraftedBy: store.DraftedByTemplate}
	if k.Ollama == nil || k.requiredReady(gateway.RoleOllama) != nil {
		return template
	}
	client := *k.Ollama
	if model := k.setting(ctx, SettingReportModel, k.cfg.OllamaModel); model != "" {
		client.Model = model
	}
	rctx, cancel := context.WithTimeout(ctx, ollama.Timeout)
	defer cancel()
	draft, err := client.DraftReport(rctx, inc)
	if err != nil {
		k.log.Warn("Ollama draft failed, using the template report", "err", err)
		return template
	}
	md, inserted := report.Validate(draft.Content, inc)
	return store.Report{Markdown: md, DraftedBy: store.DraftedByOllama, Model: draft.Model, InsertedFields: inserted}
}

// buildIncident gathers the incident record from what the keeper stored.
// It carries probe errors verbatim and never file contents.
func (k *Keeper) buildIncident(ctx context.Context, old store.WatchedSprite, st store.StepIn, target string) report.Incident {
	inc := report.Incident{
		Sprite: old.Name, Org: old.Org, SpriteID: old.SpriteID, FrozenAt: st.StartedAt, NewSprite: target,
		Decision: "The owner pressed Step in now.",
	}
	if hb, err := k.Store.LastHeartbeat(ctx, old.ID); err == nil {
		inc.StorageDriver = hb.Payload.StorageDriver
		at := hb.ReceivedAt
		inc.LastHeartbeatAt = &at
		inc.WritePendingMs = hb.Payload.WriteProbe.PendingMs
	}
	gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	if s, err := k.Sprites.Get(gctx, old.Name); err == nil {
		inc.Version = s.Version
		if inc.Org == "" {
			inc.Org = s.Organization
		}
	}
	cancel()
	var sv store.Save
	var err error
	if st.HasRestoredSeq {
		sv, err = k.Store.Save(ctx, old.ID, st.RestoredSeq)
	} else {
		sv, err = k.Store.LatestCompleteSave(ctx, old.ID)
	}
	if err == nil {
		inc.LastSaveSeq, inc.LastSaveAt = sv.Seq, sv.FinishedAt
	}
	if st.DecisionID != 0 {
		if d, err := k.Store.Decision(ctx, st.DecisionID); err == nil {
			inc.Decision = fmt.Sprintf("%s, %s", d.Outcome, d.Method.Label())
			if len(d.Probabilities) > 0 {
				inc.Probabilities = map[string]float64{}
				for c, p := range d.Probabilities {
					inc.Probabilities[string(c)] = p
				}
			}
			var in decide.Input
			if json.Unmarshal(d.Inputs, &in) == nil {
				for _, p := range in.Probes {
					inc.Probes = append(inc.Probes, report.Probe{Kind: string(p.Kind), At: p.StartedAt, OK: p.OK, ElapsedMs: p.Elapsed.Milliseconds(), Error: p.Error})
				}
			}
		}
	}
	if evs, err := k.Store.SpriteEventsBetween(ctx, old.ID, st.StartedAt.Add(-incidentTimelineWindow), k.Now().Add(time.Minute)); err == nil {
		for _, e := range evs {
			if e.Kind == "restore_progress" || e.Kind == "standby_progress" || len(inc.Timeline) >= 40 {
				continue
			}
			inc.Timeline = append(inc.Timeline, report.TimelineEntry{At: e.At, What: e.Plain})
		}
	}
	return inc
}

func (k *Keeper) uploadIncident(ctx context.Context, old store.WatchedSprite, st store.StepIn, md string) (string, error) {
	folder, err := k.spriteFolderPath(ctx, old.Name, old.SpriteID)
	if err != nil {
		return "", err
	}
	dir := folder + "/incidents/" + st.StartedAt.UTC().Format("2006-01-02T15-04-05Z")
	id, err := k.Box.EnsureFolderPath(ctx, dir)
	if err != nil {
		return "", err
	}
	if _, err := k.Box.Put(ctx, id, "INCIDENT.md", []byte(md)); err != nil {
		return "", err
	}
	return dir + "/INCIDENT.md", nil
}

// reportTitle is the report's first line without its heading marks.
func reportTitle(md string) string {
	first, _, _ := strings.Cut(strings.TrimSpace(md), "\n")
	return strings.TrimSpace(strings.TrimLeft(first, "# "))
}

// PostReport implements view.Backend. The web layer has already shown the
// owner the exact text and destination and taken a fresh confirmation; this
// only runs after that (F12 AC4). A report that was posted already returns
// its URL instead of posting twice.
func (k *Keeper) PostReport(ctx context.Context, reportID int64) (string, error) {
	rep, err := k.Store.Report(ctx, reportID)
	if errors.Is(err, store.ErrNotFound) {
		return "", view.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if rep.PostedURL != "" {
		return rep.PostedURL, nil
	}
	if k.Discourse == nil {
		return "", userErr("connector_missing", 409, missingSentence(gateway.RoleDiscourse))
	}
	if err := k.requiredReady(gateway.RoleDiscourse); err != nil {
		return "", err
	}
	cat, err := k.Discourse.HelpCategory(ctx)
	if err != nil {
		return "", userErr("forum", 502, errText(err))
	}
	topic, err := k.Discourse.CreateTopic(ctx, reportTitle(rep.Markdown), rep.Markdown, cat.ID)
	if err != nil {
		return "", userErr("forum", 502, err.Error())
	}
	if err := k.Store.MarkReportPosted(ctx, rep.ID, topic.URL); err != nil {
		return topic.URL, err
	}
	if st, err := k.Store.StepIn(ctx, rep.StepInID); err == nil {
		if ws, err := k.Store.WatchedSprite(ctx, st.OldSpriteID); err == nil {
			k.event(ctx, ws, "report_posted", fmt.Sprintf("Posted the report to the Fly forum: %s", topic.URL), map[string]any{"report_id": rep.ID, "url": topic.URL})
		}
	}
	return topic.URL, nil
}
