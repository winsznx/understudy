// Package config reads the keeper's settings from the environment
// (documented in .env.example) and builds the connector gateway client.
package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/winsznx/understudy/internal/gateway"
)

// Config holds every UNDERSTUDY_* setting the keeper and CLI read.
type Config struct {
	Listen              string
	DataDir             string
	BoxRoot             string
	DefaultSaveInterval time.Duration
	OllamaModel         string
	PublicURL           string
	KeeperName          string
	SpritesToken        string
	Pins                map[gateway.Role]string
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// Load reads the environment, applying the defaults in .env.example.
func Load() (Config, error) {
	interval, err := time.ParseDuration(env("UNDERSTUDY_DEFAULT_SAVE_INTERVAL", "30s"))
	if err != nil {
		return Config{}, fmt.Errorf("UNDERSTUDY_DEFAULT_SAVE_INTERVAL: %w", err)
	}
	if interval < 15*time.Second || interval > 300*time.Second {
		return Config{}, fmt.Errorf("UNDERSTUDY_DEFAULT_SAVE_INTERVAL must be between 15s and 300s, got %s", interval)
	}
	cfg := Config{
		Listen:              env("UNDERSTUDY_LISTEN", ":8080"),
		DataDir:             env("UNDERSTUDY_DATA_DIR", "/home/sprite/.understudy"),
		BoxRoot:             env("UNDERSTUDY_BOX_ROOT", "Understudy"),
		DefaultSaveInterval: interval,
		OllamaModel:         env("UNDERSTUDY_OLLAMA_MODEL", "gpt-oss:120b"),
		PublicURL:           os.Getenv("UNDERSTUDY_PUBLIC_URL"),
		KeeperName:          env("UNDERSTUDY_KEEPER_NAME", "understudy-keeper"),
		SpritesToken:        os.Getenv("UNDERSTUDY_SPRITES_TOKEN"),
		Pins: map[gateway.Role]string{
			gateway.RoleSprites:   os.Getenv("UNDERSTUDY_CONN_SPRITES"),
			gateway.RoleBox:       os.Getenv("UNDERSTUDY_CONN_BOX"),
			gateway.RoleTypeSafe:  os.Getenv("UNDERSTUDY_CONN_TYPESAFE"),
			gateway.RoleOllama:    os.Getenv("UNDERSTUDY_CONN_OLLAMA"),
			gateway.RolePushover:  os.Getenv("UNDERSTUDY_CONN_PUSHOVER"),
			gateway.RoleDiscourse: os.Getenv("UNDERSTUDY_CONN_DISCOURSE"),
		},
	}
	if cfg.SpritesToken == "" {
		token, err := readTokenFile(cfg.SpritesTokenPath())
		if err != nil {
			return Config{}, err
		}
		cfg.SpritesToken = token
	}
	return cfg, nil
}

// SpritesTokenPath holds the Sprites token for the V-1 fallback. The
// platform refuses a Custom API connector whose base URL is the Sprites API
// ("blocked: base URL targets the Sprites API itself", checked 2026-11-29),
// so the keeper calls the API directly. The token lives in this 0600 file
// rather than the service env, because service env is readable through the
// Sprites API.
func (c Config) SpritesTokenPath() string { return filepath.Join(c.DataDir, "sprites.token") }

func readTokenFile(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	return strings.TrimSpace(string(b)), nil
}

// DBPath is the keeper database's location.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "keeper.db") }

// MasterKeyPath is where the keeper's 32-byte master key lives (mode 0600).
func (c Config) MasterKeyPath() string { return filepath.Join(c.DataDir, "master.key") }

// BinDir holds the keeper, helper and CLI binaries.
func (c Config) BinDir() string { return filepath.Join(c.DataDir, "bin") }

// Gateway builds the connector client and loads the connector list. A
// failed list isn't fatal: the Setup screen shows why and retries.
func (c Config) Gateway(ctx context.Context) (*gateway.Client, error) {
	dir := gateway.NewDirectory(c.Pins)
	gw := gateway.New(dir)
	gw.SpritesToken = c.SpritesToken
	err := dir.Refresh(ctx, gw.HTTP, gw.Base)
	return gw, err
}
