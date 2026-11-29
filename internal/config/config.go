// Package config reads the keeper's settings from the environment
// (documented in .env.example) and builds the connector gateway client.
package config

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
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
	return Config{
		Listen:              env("UNDERSTUDY_LISTEN", ":8080"),
		DataDir:             env("UNDERSTUDY_DATA_DIR", "/home/sprite/.understudy"),
		BoxRoot:             env("UNDERSTUDY_BOX_ROOT", "Understudy"),
		DefaultSaveInterval: interval,
		OllamaModel:         env("UNDERSTUDY_OLLAMA_MODEL", "gemma4:31b"),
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
	}, nil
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
