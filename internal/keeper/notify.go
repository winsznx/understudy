package keeper

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/copy"
	"github.com/winsznx/understudy/internal/pushover"
	"github.com/winsznx/understudy/internal/store"
)

// notify records a phone notification and sends it at once (F11). Every
// notification is also an event, so nothing happens silently even when the
// phone is unreachable (principle 5).
func (k *Keeper) notify(ctx context.Context, kind copy.Kind, f copy.NotifyFacts) {
	if f.Location == nil {
		f.Location = k.Location(ctx)
	}
	if f.BoardURL == "" {
		f.BoardURL = k.PublicURL(ctx)
	}
	n := copy.Notify(kind, f)
	id, err := k.Store.QueueNotification(ctx, store.Notification{
		Kind: string(n.Kind), Priority: n.Priority, Title: n.Title, Message: n.Message, URL: n.URL,
	})
	if err != nil {
		k.log.Error("queueing notification", "kind", kind, "err", err)
		return
	}
	k.sendNotification(ctx, id, n)
}

// pushoverUser returns the owner's user key, decrypted.
func (k *Keeper) pushoverUser(ctx context.Context) string {
	enc := k.setting(ctx, SettingPushoverUser, "")
	if enc == "" {
		return ""
	}
	raw, err := decodeHex(enc)
	if err != nil {
		return ""
	}
	key, err := open(k.master, raw)
	if err != nil {
		return ""
	}
	return string(key)
}

// quiet reports whether t falls inside the owner's quiet hours.
func (k *Keeper) quiet(ctx context.Context, t time.Time) bool {
	from, to := k.setting(ctx, SettingQuietFrom, ""), k.setting(ctx, SettingQuietTo, "")
	if from == "" || to == "" {
		return false
	}
	f, err1 := time.Parse("15:04", from)
	e, err2 := time.Parse("15:04", to)
	if err1 != nil || err2 != nil {
		return false
	}
	local := t.In(k.Location(ctx))
	m := local.Hour()*60 + local.Minute()
	fm, em := f.Hour()*60+f.Minute(), e.Hour()*60+e.Minute()
	if fm <= em {
		return m >= fm && m < em
	}
	return m >= fm || m < em
}

func (k *Keeper) sendNotification(ctx context.Context, id int64, n copy.Notification) {
	if k.Pushover == nil {
		return
	}
	user := k.pushoverUser(ctx)
	if user == "" {
		_ = k.Store.MarkNotificationFailed(ctx, id, "no Pushover user key in Settings")
		return
	}
	if until, err := time.Parse(time.RFC3339, k.setting(ctx, SettingPausedUntil, "")); err == nil && k.Now().Before(until) {
		_ = k.Store.MarkNotificationSuppressed(ctx, id, "phone notifications paused after Pushover's monthly limit")
		return
	}
	if n.Priority == 0 && k.quiet(ctx, k.Now()) {
		_ = k.Store.MarkNotificationSuppressed(ctx, id, "quiet hours")
		return
	}
	res, err := k.Pushover.Send(ctx, pushover.Message{
		User: user, Title: n.Title, Message: n.Message, URL: n.URL, URLTitle: n.URLTitle, Priority: n.Priority,
	})
	var limit *pushover.MonthlyLimitError
	switch {
	case errors.As(err, &limit):
		reset := limit.ResetAt
		if reset.IsZero() {
			reset = k.Now().AddDate(0, 1, 0)
		}
		_ = k.Store.SetSetting(ctx, SettingPausedUntil, reset.UTC().Format(time.RFC3339))
		_ = k.Store.MarkNotificationFailed(ctx, id, err.Error())
		k.publishBoard(ctx)
	case err != nil:
		_ = k.Store.MarkNotificationFailed(ctx, id, err.Error())
		k.log.Warn("notification failed", "kind", n.Kind, "err", err)
	case res.Suppressed:
		_ = k.Store.MarkNotificationSuppressed(ctx, id, "quiet hours")
	default:
		_ = k.Store.MarkNotificationSent(ctx, id, res.Request)
	}
}

// notifyLoop retries queued notifications left behind by a restart.
func (k *Keeper) notifyLoop(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		queued, err := k.Store.QueuedNotifications(ctx)
		if err != nil {
			continue
		}
		for _, q := range queued {
			if k.Now().Sub(q.CreatedAt) > 30*time.Minute {
				_ = k.Store.MarkNotificationFailed(ctx, q.ID, "too old to send")
				continue
			}
			k.sendNotification(ctx, q.ID, copy.Notification{
				Kind: copy.Kind(q.Kind), Priority: q.Priority, Title: q.Title, Message: q.Message, URL: q.URL,
				URLTitle: urlTitle(q.URL),
			})
		}
	}
}

func urlTitle(u string) string {
	if strings.TrimSpace(u) == "" {
		return ""
	}
	return "Open Understudy"
}

// TestNotification implements view.Backend.
func (k *Keeper) TestNotification(ctx context.Context) error {
	user := k.pushoverUser(ctx)
	if user == "" {
		return userErr("no_user_key", 400, "Enter your Pushover user key first.")
	}
	n := copy.Notify(copy.NotifyTest, copy.NotifyFacts{})
	_, err := k.Pushover.Send(ctx, pushover.Message{User: user, Title: n.Title, Message: n.Message, Priority: n.Priority})
	if err != nil {
		var api *pushover.APIError
		if errors.As(err, &api) && len(api.Errors) > 0 {
			return userErr("pushover", 502, strings.Join(api.Errors, " "))
		}
		return userErr("pushover", 502, err.Error())
	}
	return nil
}
