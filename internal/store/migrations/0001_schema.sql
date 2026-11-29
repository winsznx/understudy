-- PRD section 15.1, copied verbatim. Later changes go in later migrations.

CREATE TABLE setting (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);

CREATE TABLE watched_sprite (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL UNIQUE,
  sprite_id     TEXT NOT NULL,             -- from SpriteResponse.id
  org           TEXT NOT NULL,
  labels_json   TEXT NOT NULL,             -- labels at watch time
  standby_name  TEXT,
  standby_state TEXT NOT NULL DEFAULT 'none',  -- none|building|asleep|refreshing|broken
  state         TEXT NOT NULL DEFAULT 'setting_up', -- setting_up|protected|late|evaluating|busy|asking|stepping_in|moved|platform_trouble|helper_stopped|attention|retired
  auto_step_in  INTEGER NOT NULL DEFAULT 1,
  save_interval_s INTEGER NOT NULL DEFAULT 30 CHECK (save_interval_s BETWEEN 15 AND 300),
  skip_paths_json TEXT NOT NULL DEFAULT '[]',
  rehearse      TEXT NOT NULL DEFAULT 'daily_if_used', -- daily_if_used|weekly|manual
  hmac_key_enc  BLOB NOT NULL,             -- encrypted with keeper master key
  url_auth      TEXT,                      -- sprite|public
  replaced_by   INTEGER REFERENCES watched_sprite(id),
  created_at    TEXT NOT NULL,
  retired_at    TEXT
);

CREATE TABLE heartbeat (
  sprite_id INTEGER NOT NULL REFERENCES watched_sprite(id),
  seq       INTEGER NOT NULL,
  sent_at   TEXT NOT NULL,
  received_at TEXT NOT NULL,
  payload_json TEXT NOT NULL,
  PRIMARY KEY (sprite_id, seq)
);                                          -- rows older than 24 h pruned hourly

CREATE TABLE save (
  sprite_id  INTEGER NOT NULL REFERENCES watched_sprite(id),
  seq        INTEGER NOT NULL,
  kind       TEXT NOT NULL CHECK (kind IN ('base','delta','emergency')),
  base_seq   INTEGER NOT NULL,
  started_at TEXT NOT NULL,
  finished_at TEXT,
  files      INTEGER NOT NULL,
  bytes      INTEGER NOT NULL,
  parts_json TEXT NOT NULL,                -- [{box_file_id, name, bytes, sha256}]
  skipped_json TEXT NOT NULL DEFAULT '[]', -- [{path, reason}]
  status     TEXT NOT NULL CHECK (status IN ('uploading','complete','failed','pruned')),
  PRIMARY KEY (sprite_id, seq)
);

CREATE TABLE env_manifest (
  sprite_id INTEGER NOT NULL REFERENCES watched_sprite(id),
  version   INTEGER NOT NULL,
  captured_at TEXT NOT NULL,
  manifest_json TEXT NOT NULL,
  PRIMARY KEY (sprite_id, version)
);

CREATE TABLE decision (
  id INTEGER PRIMARY KEY,
  sprite_id INTEGER NOT NULL REFERENCES watched_sprite(id),
  at TEXT NOT NULL,
  inputs_json TEXT NOT NULL,               -- signals + probe results, verbatim errors
  method TEXT NOT NULL CHECK (method IN ('rule','jev','rule_fallback')),
  jev_model TEXT, jev_latency_ms INTEGER,
  probabilities_json TEXT, confidence REAL,
  vetoes_json TEXT NOT NULL DEFAULT '[]',
  outcome TEXT NOT NULL,                   -- healthy|asleep|busy|frozen|platform_trouble|helper_stopped
  action TEXT NOT NULL                     -- none|ask|step_in|restart_helper
);

CREATE TABLE stepin (
  id INTEGER PRIMARY KEY,
  old_sprite_id INTEGER NOT NULL REFERENCES watched_sprite(id),
  new_name TEXT NOT NULL,
  decision_id INTEGER REFERENCES decision(id),
  trigger TEXT NOT NULL CHECK (trigger IN ('auto','asked','manual')),
  state TEXT NOT NULL,                     -- step name currently running, or done|failed
  steps_json TEXT NOT NULL,                -- [{name, status, started_at, finished_at, detail}]
  restored_seq INTEGER, files_restored INTEGER, files_pending_estimate INTEGER,
  started_at TEXT NOT NULL, finished_at TEXT, error TEXT
);

CREATE UNIQUE INDEX one_active_stepin ON stepin(old_sprite_id) WHERE state NOT IN ('done','failed');

CREATE TABLE rehearsal (
  id INTEGER PRIMARY KEY,
  sprite_id INTEGER NOT NULL REFERENCES watched_sprite(id),
  drill_name TEXT NOT NULL, restored_seq INTEGER,
  started_at TEXT NOT NULL, finished_at TEXT,
  duration_ms INTEGER, differences_json TEXT, deleted INTEGER NOT NULL DEFAULT 0,
  status TEXT NOT NULL CHECK (status IN ('running','passed','differences','failed'))
);

CREATE TABLE report (
  id INTEGER PRIMARY KEY,
  stepin_id INTEGER NOT NULL REFERENCES stepin(id),
  markdown TEXT NOT NULL,
  drafted_by TEXT NOT NULL CHECK (drafted_by IN ('ollama','template')),
  model TEXT, inserted_fields_json TEXT NOT NULL DEFAULT '[]',
  posted_url TEXT, posted_at TEXT, created_at TEXT NOT NULL
);

CREATE TABLE notification (
  id INTEGER PRIMARY KEY, kind TEXT NOT NULL, priority INTEGER NOT NULL,
  title TEXT NOT NULL, message TEXT NOT NULL, url TEXT,
  status TEXT NOT NULL CHECK (status IN ('queued','sent','failed','suppressed')),
  provider_request_id TEXT, error TEXT, created_at TEXT NOT NULL, sent_at TEXT
);

CREATE TABLE event (
  id INTEGER PRIMARY KEY, at TEXT NOT NULL,
  sprite_id INTEGER REFERENCES watched_sprite(id),
  kind TEXT NOT NULL, plain TEXT NOT NULL, data_json TEXT NOT NULL DEFAULT '{}'
);                                          -- drives the timeline and SSE

CREATE TABLE login_token (hash TEXT PRIMARY KEY, expires_at TEXT NOT NULL, used_at TEXT);
CREATE TABLE web_session (hash TEXT PRIMARY KEY, csrf TEXT NOT NULL, expires_at TEXT NOT NULL, created_at TEXT NOT NULL);
