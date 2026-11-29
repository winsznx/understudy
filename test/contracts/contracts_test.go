// Package contracts checks that the clients parse response shapes recorded
// from real calls (PRD 20.2). Each fixture in testdata says when and how it
// was recorded. These guard against regressions; they don't replace the
// live suite.
package contracts

import (
	"os"
	"testing"

	"github.com/winsznx/understudy/internal/gateway"
)

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestGatewayListBeforeAnyConnector(t *testing.T) {
	conns, err := gateway.ParseList(fixture(t, "gateway-list-empty.json"), gateway.DefaultBase)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[gateway.Role]bool{}
	for _, c := range conns {
		if c.Connected {
			t.Errorf("%s reported connected in a list with no connections", c.Provider)
		}
		seen[c.Role] = true
	}
	for _, r := range []gateway.Role{gateway.RoleBox, gateway.RoleTypeSafe, gateway.RoleOllama, gateway.RolePushover, gateway.RoleDiscourse} {
		if !seen[r] {
			t.Errorf("provider for %s not recognised in the live list", r)
		}
	}
	if seen[gateway.RoleSprites] {
		t.Error("the generic Custom API entry must not be taken for the Sprites API connector")
	}
}
