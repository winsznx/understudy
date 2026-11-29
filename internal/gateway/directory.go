package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Connection is one provider entry from GET /v1/gateway/list.
type Connection struct {
	Role         Role   `json:"role"`
	Provider     string `json:"provider"`
	ID           string `json:"connection_id"`
	Name         string `json:"name,omitempty"`
	BaseURL      string `json:"gateway_base_url,omitempty"`
	UsageSnippet string `json:"usage_snippet,omitempty"`
	SetupURL     string `json:"setup_url,omitempty"`
	Connected    bool   `json:"connected"`
}

// providerAliases maps provider names seen in /v1/gateway/list to roles,
// case-insensitively. Exact names are V-11; aliases cover the likely spellings.
var providerAliases = map[string]Role{
	"box":            RoleBox,
	"typesafe":       RoleTypeSafe,
	"typesafe-ai":    RoleTypeSafe,
	"typesafe_ai":    RoleTypeSafe,
	"jev":            RoleTypeSafe,
	"ollama":         RoleOllama,
	"ollama-cloud":   RoleOllama,
	"ollama_cloud":   RoleOllama,
	"pushover":       RolePushover,
	"discourse":      RoleDiscourse,
	"custom_api":     RoleSprites,
	"custom-api":     RoleSprites,
	"sprites":        RoleSprites,
	"sprites-api":    RoleSprites,
	"sprites_api":    RoleSprites,
	"spritesapi":     RoleSprites,
	"community":      RoleDiscourse,
	"community.fly":  RoleDiscourse,
	"fly-community":  RoleDiscourse,
	"discourse-user": RoleDiscourse,
}

// RoleFor maps a provider name (and, for Custom API connectors, the
// connector's own name or base URL) to a role.
func RoleFor(provider, name, baseURL string) (Role, bool) {
	p := strings.ToLower(strings.TrimSpace(provider))
	if r, ok := providerAliases[p]; ok {
		if r == RoleSprites && !looksLikeSprites(name, baseURL) {
			return "", false
		}
		return r, true
	}
	return "", false
}

func looksLikeSprites(name, baseURL string) bool {
	n := strings.ToLower(name)
	return strings.Contains(n, "sprite") || strings.Contains(strings.ToLower(baseURL), "api.sprites.dev") || n == ""
}

// Directory caches the connector list and any pinned connection IDs.
type Directory struct {
	mu        sync.RWMutex
	conns     map[Role]Connection
	pins      map[Role]string
	fetchedAt time.Time
	raw       []byte
}

// NewDirectory returns an empty directory with optional pinned IDs.
func NewDirectory(pins map[Role]string) *Directory {
	p := map[Role]string{}
	for k, v := range pins {
		if v != "" {
			p[k] = v
		}
	}
	return &Directory{conns: map[Role]Connection{}, pins: p}
}

// Get returns the connection for a role.
func (d *Directory) Get(r Role) (Connection, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	c, ok := d.conns[r]
	return c, ok
}

// All returns a copy of every known connection keyed by role.
func (d *Directory) All() map[Role]Connection {
	d.mu.RLock()
	defer d.mu.RUnlock()
	out := make(map[Role]Connection, len(d.conns))
	for k, v := range d.conns {
		out[k] = v
	}
	return out
}

// FetchedAt is when the list was last loaded.
func (d *Directory) FetchedAt() time.Time {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.fetchedAt
}

// Raw returns the last list response body, for recording contract fixtures.
func (d *Directory) Raw() []byte {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return append([]byte(nil), d.raw...)
}

// Set installs a connection directly (tests and the V-1 fallback).
func (d *Directory) Set(c Connection) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.conns[c.Role] = c
}

// Refresh calls GET <base>/v1/gateway/list and rebuilds the directory.
func (d *Directory) Refresh(ctx context.Context, hc *http.Client, base string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/v1/gateway/list", nil)
	if err != nil {
		return err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("listing connectors: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return fmt.Errorf("listing connectors: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return &Error{Role: "gateway", Method: http.MethodGet, Path: "/v1/gateway/list", Status: resp.StatusCode, Body: string(body)}
	}
	conns, err := ParseList(body, base)
	if err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.raw = body
	d.fetchedAt = time.Now()
	d.conns = map[Role]Connection{}
	for _, c := range conns {
		pinned, hasPin := d.pins[c.Role]
		if hasPin && c.ID != pinned {
			continue
		}
		if existing, ok := d.conns[c.Role]; ok && existing.Connected && !c.Connected {
			continue
		}
		d.conns[c.Role] = c
	}
	return nil
}

// ParseList reads a /v1/gateway/list body. The response shape is only
// partly documented ("connected providers with gateway_base_url and
// usage_snippet, unconfigured ones with setup_url"), so this accepts a
// top-level array or any object holding arrays of provider entries.
func ParseList(body []byte, base string) ([]Connection, error) {
	var root any
	if err := json.Unmarshal(body, &root); err != nil {
		return nil, fmt.Errorf("parsing connector list: %w", err)
	}
	var out []Connection
	var walk func(v any, hint string)
	walk = func(v any, hint string) {
		switch t := v.(type) {
		case []any:
			for _, item := range t {
				walk(item, hint)
			}
		case map[string]any:
			if c, ok := entry(t, hint, base); ok {
				out = append(out, c)
				return
			}
			for k, child := range t {
				walk(child, k)
			}
		}
	}
	walk(root, "")
	return out, nil
}

func str(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func entry(m map[string]any, hint, base string) (Connection, bool) {
	provider := str(m, "provider", "provider_name", "type", "slug")
	if provider == "" {
		return Connection{}, false
	}
	c := Connection{
		Provider:     provider,
		ID:           str(m, "connection_id", "id", "connector_id"),
		Name:         str(m, "name", "display_name"),
		BaseURL:      str(m, "gateway_base_url", "gateway_url", "base_url"),
		UsageSnippet: str(m, "usage_snippet"),
		SetupURL:     str(m, "setup_url"),
	}
	upstream := str(m, "base_api_url", "api_base_url")
	if c.BaseURL == "" && c.ID != "" && c.SetupURL == "" {
		c.BaseURL = strings.TrimRight(base, "/") + "/v1/gateway/" + provider + "/" + c.ID
	}
	h := strings.ToLower(hint)
	c.Connected = c.BaseURL != "" && !strings.Contains(h, "available") && !strings.Contains(h, "unconfigured")
	if b, ok := m["connected"].(bool); ok {
		c.Connected = b && c.BaseURL != ""
	}
	role, ok := RoleFor(provider, c.Name, upstream+" "+c.UsageSnippet)
	if !ok {
		return Connection{}, false
	}
	c.Role = role
	return c, true
}
