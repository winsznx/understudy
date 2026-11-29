package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strconv"
	"time"

	"github.com/winsznx/understudy/internal/box"
	"github.com/winsznx/understudy/internal/gateway"
	"github.com/winsznx/understudy/internal/proto"
)

// helperConfig is read from the service env the keeper set (proto/env.go).
type helperConfig struct {
	Sprite         string
	SpriteID       string
	KeeperURL      string
	Key            []byte
	BoxRoot        string
	BoxFolder      string
	SaveInterval   time.Duration
	SkipPaths      []string
	AllowPaths     []string
	NeverCopyExtra []string
	PushoverUser   string
	OnlySessions   bool
	Home           string
}

func jsonList(key string) ([]string, error) {
	v := os.Getenv(key)
	if v == "" {
		return nil, nil
	}
	var out []string
	if err := json.Unmarshal([]byte(v), &out); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return out, nil
}

// loadConfig reads the env. needKeeper is false for restore and manifest,
// which run on a standby that has no key of its own yet.
func loadConfig(needKeeper bool) (helperConfig, error) {
	c := helperConfig{
		Sprite:       os.Getenv(proto.EnvSprite),
		SpriteID:     os.Getenv(proto.EnvSpriteID),
		KeeperURL:    os.Getenv(proto.EnvKeeperURL),
		BoxRoot:      os.Getenv(proto.EnvBoxRoot),
		BoxFolder:    os.Getenv(proto.EnvBoxFolder),
		PushoverUser: os.Getenv(proto.EnvPushoverUser),
		Home:         os.Getenv(proto.EnvHome),
		SaveInterval: 30 * time.Second,
	}
	if c.Home == "" {
		c.Home = "/home/sprite"
	}
	if c.BoxRoot == "" {
		c.BoxRoot = "Understudy"
	}
	if v := os.Getenv(proto.EnvSaveInterval); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			n, nerr := strconv.Atoi(v)
			d, err = time.Duration(n)*time.Second, nerr
		}
		if err != nil || d < 15*time.Second || d > 300*time.Second {
			return c, fmt.Errorf("%s must be 15s to 300s, got %q", proto.EnvSaveInterval, v)
		}
		c.SaveInterval = d
	}
	c.OnlySessions = os.Getenv(proto.EnvOnlySessions) == "1"
	var err error
	if c.SkipPaths, err = jsonList(proto.EnvSkipPaths); err != nil {
		return c, err
	}
	if c.AllowPaths, err = jsonList(proto.EnvAllowPaths); err != nil {
		return c, err
	}
	if c.NeverCopyExtra, err = jsonList(proto.EnvNeverCopyExtra); err != nil {
		return c, err
	}
	if !needKeeper {
		return c, nil
	}
	if c.Sprite == "" || c.KeeperURL == "" || c.BoxFolder == "" {
		return c, errors.New("missing service env: this command runs as the Sprite Service the keeper creates")
	}
	key, err := hex.DecodeString(os.Getenv(proto.EnvHMACKey))
	if err != nil || len(key) != 32 {
		return c, fmt.Errorf("%s must be 64 hex characters", proto.EnvHMACKey)
	}
	c.Key = key
	return c, nil
}

// connect builds the gateway client. Box and Pushover are reached through
// connectors, which the gateway attaches by this Sprite's identity.
func connect(ctx context.Context, root string) (*gateway.Client, *box.Client, error) {
	dir := gateway.NewDirectory(map[gateway.Role]string{
		gateway.RoleBox:      os.Getenv("UNDERSTUDY_CONN_BOX"),
		gateway.RolePushover: os.Getenv("UNDERSTUDY_CONN_PUSHOVER"),
	})
	gw := gateway.New(dir)
	if err := dir.Refresh(ctx, gw.HTTP, gw.Base); err != nil {
		return gw, nil, fmt.Errorf("listing connectors: %w", err)
	}
	bx := box.New(gw)
	bx.Root = root
	return gw, bx, nil
}

func savesPath(folder, name string) string { return path.Join(folder, "saves", name) }
