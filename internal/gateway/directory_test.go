package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

const listBody = `{
  "connected": [
    {"provider": "box", "connection_id": "conn_box1", "gateway_base_url": "https://api.sprites.dev/v1/gateway/box/conn_box1", "usage_snippet": "curl ..."},
    {"provider": "custom_api", "connection_id": "conn_sp1", "name": "sprites-api", "gateway_base_url": "https://api.sprites.dev/v1/gateway/custom_api/conn_sp1"},
    {"provider": "custom_api", "connection_id": "conn_other", "name": "acme-api", "gateway_base_url": "https://api.sprites.dev/v1/gateway/custom_api/conn_other", "base_api_url": "https://api.acme.example"},
    {"provider": "Pushover", "connection_id": "conn_po", "gateway_base_url": "https://api.sprites.dev/v1/gateway/pushover/conn_po"}
  ],
  "available": [
    {"provider": "ollama", "setup_url": "https://sprites.dev/connectors/new?provider=ollama"},
    {"provider": "github", "setup_url": "https://sprites.dev/connectors/new?provider=github"}
  ]
}`

func TestParseList(t *testing.T) {
	conns, err := ParseList([]byte(listBody), DefaultBase)
	if err != nil {
		t.Fatal(err)
	}
	got := map[Role]Connection{}
	for _, c := range conns {
		got[c.Role] = c
	}
	if c := got[RoleBox]; !c.Connected || c.ID != "conn_box1" {
		t.Errorf("box = %+v", c)
	}
	if c := got[RoleSprites]; !c.Connected || c.ID != "conn_sp1" {
		t.Errorf("sprites = %+v (acme custom API must not map to sprites)", c)
	}
	if c := got[RolePushover]; !c.Connected {
		t.Errorf("pushover = %+v", c)
	}
	if c := got[RoleOllama]; c.Connected || c.SetupURL == "" {
		t.Errorf("ollama = %+v", c)
	}
	if _, ok := got[RoleTypeSafe]; ok {
		t.Errorf("typesafe should be absent")
	}
}

func TestParseListArray(t *testing.T) {
	conns, err := ParseList([]byte(`[{"provider":"typesafe","id":"c1"}]`), "https://gw.example")
	if err != nil || len(conns) != 1 {
		t.Fatalf("conns=%v err=%v", conns, err)
	}
	if conns[0].BaseURL != "https://gw.example/v1/gateway/typesafe/c1" || !conns[0].Connected {
		t.Fatalf("%+v", conns[0])
	}
}

func TestRefreshHonoursPins(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `[{"provider":"box","connection_id":"a","gateway_base_url":"https://x/a"},{"provider":"box","connection_id":"b","gateway_base_url":"https://x/b"}]`)
	}))
	defer srv.Close()
	d := NewDirectory(map[Role]string{RoleBox: "b"})
	if err := d.Refresh(context.Background(), srv.Client(), srv.URL); err != nil {
		t.Fatal(err)
	}
	if c, _ := d.Get(RoleBox); c.ID != "b" {
		t.Fatalf("pinned box = %+v", c)
	}
}

func TestRefreshError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer srv.Close()
	err := NewDirectory(nil).Refresh(context.Background(), srv.Client(), srv.URL)
	if StatusOf(err) != http.StatusUnauthorized {
		t.Fatalf("err = %v", err)
	}
}
