-- Columns and indexes the keeper needs on top of 15.1.

-- The Box folder ID saves the keeper a path lookup on every index upload.
ALTER TABLE watched_sprite ADD COLUMN box_folder_id TEXT;

-- Last accepted heartbeat, cached so the seq check (16.2) and the board read
-- one row instead of scanning heartbeat history.
ALTER TABLE watched_sprite ADD COLUMN last_boot_id TEXT;
ALTER TABLE watched_sprite ADD COLUMN last_seq INTEGER;
ALTER TABLE watched_sprite ADD COLUMN last_heartbeat_at TEXT;
ALTER TABLE watched_sprite ADD COLUMN last_heartbeat_json TEXT;

-- When the card entered its current state, for "No word from mason for 28 s"
-- and the 10-minute give-up.
ALTER TABLE watched_sprite ADD COLUMN state_since TEXT;

-- 15.1 keys heartbeats by (sprite_id, seq), but a helper restart starts seq at
-- 1 again with a new boot_id (16.2), which would collide with rows still
-- inside the 24 h window. The key has to include boot_id.
CREATE TABLE heartbeat_v2 (
  sprite_id   INTEGER NOT NULL REFERENCES watched_sprite(id),
  boot_id     TEXT NOT NULL,
  seq         INTEGER NOT NULL,
  sent_at     TEXT NOT NULL,
  received_at TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  PRIMARY KEY (sprite_id, boot_id, seq)
);
INSERT INTO heartbeat_v2 (sprite_id, boot_id, seq, sent_at, received_at, payload_json)
  SELECT sprite_id, COALESCE(json_extract(payload_json, '$.boot_id'), ''), seq, sent_at, received_at, payload_json
  FROM heartbeat;
DROP TABLE heartbeat;
ALTER TABLE heartbeat_v2 RENAME TO heartbeat;

CREATE INDEX heartbeat_by_received ON heartbeat(sprite_id, received_at);
CREATE INDEX heartbeat_received ON heartbeat(received_at);
CREATE INDEX decision_by_sprite ON decision(sprite_id, at);
CREATE INDEX event_by_sprite ON event(sprite_id, id);
CREATE INDEX stepin_by_old ON stepin(old_sprite_id, started_at);
CREATE INDEX rehearsal_by_sprite ON rehearsal(sprite_id, started_at);
CREATE INDEX report_by_stepin ON report(stepin_id);
CREATE INDEX notification_by_status ON notification(status, id);
CREATE INDEX login_token_expiry ON login_token(expires_at);
CREATE INDEX web_session_expiry ON web_session(expires_at);
