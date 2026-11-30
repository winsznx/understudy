package sprites

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStandbyName(t *testing.T) {
	if got := StandbyName("mason", 1); got != "mason-understudy" {
		t.Fatalf("n=1: %s", got)
	}
	if got := StandbyName("mason", 3); got != "mason-understudy-3" {
		t.Fatalf("n=3: %s", got)
	}
	long := strings.Repeat("a", 60)
	got := StandbyName(long, 2)
	if len(got) > MaxNameLen || !strings.HasSuffix(got, "-understudy-2") {
		t.Fatalf("long: %s (%d)", got, len(got))
	}
	if other := StandbyName(strings.Repeat("a", 59)+"b", 2); other == got {
		t.Fatalf("hash suffix didn't separate names: %s", other)
	}
	if again := StandbyName(long, 2); again != got {
		t.Fatalf("not stable: %s vs %s", again, got)
	}
}

func TestPickStandbyName(t *testing.T) {
	taken := map[string]bool{"mason-understudy": true, "mason-understudy-2": true}
	got, err := PickStandbyName("mason", func(n string) (bool, error) { return taken[n], nil })
	if err != nil || got != "mason-understudy-3" {
		t.Fatalf("%s %v", got, err)
	}
}

func TestFreeStandbyNameUsesPrefixList(t *testing.T) {
	c, _ := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sprites" {
			t.Errorf("used %s instead of list", r.URL.Path)
		}
		switch r.URL.Query().Get("prefix") {
		case "mason-understudy":
			io.WriteString(w, `{"sprites":[{"name":"mason-understudy"},{"name":"mason-understudy-2"}],"has_more":false}`)
		case "mason-understudy-2":
			io.WriteString(w, `{"sprites":[{"name":"mason-understudy-2"}],"has_more":false}`)
		default:
			io.WriteString(w, `{"sprites":[],"has_more":false}`)
		}
	})
	got, err := c.FreeStandbyName(context.Background(), "mason")
	if err != nil || got != "mason-understudy-3" {
		t.Fatalf("%s %v", got, err)
	}
}

func TestDrillName(t *testing.T) {
	at := time.Date(2026, 11, 28, 15, 20, 0, 0, time.FixedZone("CET", 3600))
	if got := DrillName("mason", at); got != "understudy-drill-mason-202611281420" {
		t.Fatalf("%s", got)
	}
	long := DrillName(strings.Repeat("m", 70), at)
	if len(long) > MaxNameLen || !IsDrillName(long) || !strings.HasSuffix(long, "-202611281420") {
		t.Fatalf("long drill %s (%d)", long, len(long))
	}
}

func TestStandbyOfAStandbyIsNumbered(t *testing.T) {
	taken := map[string]bool{"mason-understudy": true}
	got, err := PickStandbyName("mason-understudy", func(c string) (bool, error) { return taken[c], nil })
	if err != nil || got != "mason-understudy-2" {
		t.Fatalf("got %q, %v", got, err)
	}
	for in, want := range map[string]string{"mason": "mason", "mason-understudy": "mason", "mason-understudy-3": "mason", "understudy": "understudy", "mason-understudy-understudy-2": "mason"} {
		if got := BaseName(in); got != want {
			t.Errorf("BaseName(%q) = %q, want %q", in, got, want)
		}
	}
}
