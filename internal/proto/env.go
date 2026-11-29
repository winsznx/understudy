package proto

// Environment variables the keeper sets on the helper's Sprite Service. The
// HMAC key travels here because the service env is the only place the
// platform keeps per-service configuration; restore strips these from any
// service it recreates, and restore-keeper replaces the key.
const (
	EnvSprite         = "UNDERSTUDY_SPRITE"
	EnvSpriteID       = "UNDERSTUDY_SPRITE_ID"
	EnvKeeperURL      = "UNDERSTUDY_KEEPER_URL"
	EnvHMACKey        = "UNDERSTUDY_HMAC_KEY"
	EnvBoxRoot        = "UNDERSTUDY_BOX_ROOT"
	EnvBoxFolder      = "UNDERSTUDY_BOX_FOLDER"
	EnvSaveInterval   = "UNDERSTUDY_SAVE_INTERVAL"
	EnvSkipPaths      = "UNDERSTUDY_SKIP_PATHS"
	EnvAllowPaths     = "UNDERSTUDY_ALLOW_PATHS"
	EnvNeverCopyExtra = "UNDERSTUDY_NEVER_COPY_EXTRA"
	EnvPushoverUser   = "UNDERSTUDY_PUSHOVER_USER"
	EnvOnlySessions   = "UNDERSTUDY_BEAT_ONLY_WITH_SESSIONS"
	EnvHome           = "UNDERSTUDY_HOME"
)

// UnderstudyEnvKeys lists every key above, so restore can strip them from
// recreated services (F9 AC4).
var UnderstudyEnvKeys = []string{
	EnvSprite, EnvSpriteID, EnvKeeperURL, EnvHMACKey, EnvBoxRoot, EnvBoxFolder, EnvSaveInterval,
	EnvSkipPaths, EnvAllowPaths, EnvNeverCopyExtra, EnvPushoverUser, EnvOnlySessions, EnvHome,
}

// HelperPath is where the keeper installs the helper on a Sprite.
const HelperPath = "/home/sprite/.understudy/bin/understudy-helper"
