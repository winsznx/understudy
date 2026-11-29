package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpritesTokenFromFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("UNDERSTUDY_DATA_DIR", dir)
	t.Setenv("UNDERSTUDY_SPRITES_TOKEN", "")
	c, err := Load()
	if err != nil || c.SpritesToken != "" {
		t.Fatalf("no file: %q %v", c.SpritesToken, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sprites.token"), []byte("tok-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c, err = Load(); err != nil || c.SpritesToken != "tok-from-file" {
		t.Fatalf("file: %q %v", c.SpritesToken, err)
	}
	t.Setenv("UNDERSTUDY_SPRITES_TOKEN", "tok-from-env")
	if c, err = Load(); err != nil || c.SpritesToken != "tok-from-env" {
		t.Fatalf("env wins: %q %v", c.SpritesToken, err)
	}
}

func TestIntervalBounds(t *testing.T) {
	t.Setenv("UNDERSTUDY_DATA_DIR", t.TempDir())
	t.Setenv("UNDERSTUDY_DEFAULT_SAVE_INTERVAL", "5s")
	if _, err := Load(); err == nil {
		t.Fatal("accepted a 5 s interval")
	}
}
