package control

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/winsznx/understudy/internal/view"
)

type fake struct{ watched, pushover string }

func (f *fake) Board(context.Context) (view.Board, error) {
	return view.Board{Cards: []view.Card{{Name: "mason", Status: "mason: saved 12 s ago · disk writes 4 ms · standby asleep."}}}, nil
}
func (f *fake) Watch(_ context.Context, r view.WatchRequest) error { f.watched = r.Name; return nil }
func (f *fake) StepInNow(_ context.Context, name, confirm string) (int64, error) {
	if name != confirm {
		return 0, &view.UserError{Status: 400, Message: "Type the Sprite's name to confirm."}
	}
	return 9, nil
}
func (f *fake) StepInView(context.Context, int64) (view.StepIn, error) {
	return view.StepIn{ID: 9}, nil
}
func (f *fake) LoginURL(context.Context) (string, error)             { return "https://k/auth/login?t=x", nil }
func (f *fake) SimulateFreeze(context.Context, string, string) error { return nil }
func (f *fake) UpdateSettings(_ context.Context, u view.SettingsUpdate) error {
	if u.PushoverKey != nil {
		f.pushover = *u.PushoverKey
	}
	return nil
}

func TestSocketRoundTrip(t *testing.T) {
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	l, err := Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, SocketName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode %v err %v", fi.Mode().Perm(), err)
	}
	f := &fake{}
	srv := &http.Server{Handler: Handler(f)}
	go srv.Serve(l)
	defer srv.Close()

	c := Dial(dir)
	ctx := context.Background()
	var b view.Board
	if err := c.Do(ctx, "GET", "/status", nil, &b); err != nil || len(b.Cards) != 1 {
		t.Fatalf("status: %v %+v", err, b)
	}
	if err := c.Do(ctx, "POST", "/watch", view.WatchRequest{Name: "mason"}, nil); err != nil || f.watched != "mason" {
		t.Fatalf("watch: %v", err)
	}
	err = c.Do(ctx, "POST", "/step-in", map[string]string{"Name": "mason", "Confirm": "nope"}, nil)
	if err == nil || err.Error() != "Type the Sprite's name to confirm." {
		t.Fatalf("step-in mismatch: %v", err)
	}
	key := "u123456789012345678901234567890"
	if err := c.Do(ctx, "PATCH", "/settings", view.SettingsUpdate{PushoverKey: &key}, nil); err != nil || f.pushover != key {
		t.Fatalf("settings: %v", err)
	}
	var out map[string]int64
	if err := c.Do(ctx, "POST", "/step-in", map[string]string{"Name": "mason", "Confirm": "mason"}, &out); err != nil || out["id"] != 9 {
		t.Fatalf("step-in: %v %v", err, out)
	}
}

func TestKeeperDown(t *testing.T) {
	err := Dial(t.TempDir()).Do(context.Background(), "GET", "/status", nil, nil)
	if err != ErrKeeperDown {
		t.Fatalf("err = %v", err)
	}
}
