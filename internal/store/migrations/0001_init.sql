-- Times are UTC milliseconds since 1970. Lists and structures that SQL never looks inside are JSON.

CREATE TABLE profile (
  id           INTEGER PRIMARY KEY,
  name         TEXT NOT NULL COLLATE NOCASE UNIQUE,
  audio_only   INTEGER NOT NULL,
  max_height   INTEGER NOT NULL,
  sub_langs    TEXT NOT NULL,
  auto_subs    INTEGER NOT NULL,
  sponsorblock INTEGER NOT NULL,
  extra_args   TEXT NOT NULL
) STRICT;

CREATE TABLE library (
  id            INTEGER PRIMARY KEY,
  name          TEXT NOT NULL COLLATE NOCASE UNIQUE,
  path          TEXT NOT NULL UNIQUE,
  layout        TEXT NOT NULL,
  template      TEXT NOT NULL,
  profile_id    INTEGER NOT NULL REFERENCES profile(id),
  jellyfin_path TEXT NOT NULL,
  is_default    INTEGER NOT NULL
) STRICT;
CREATE UNIQUE INDEX library_one_default ON library(is_default) WHERE is_default = 1;

CREATE TABLE rule (
  id         INTEGER PRIMARY KEY,
  position   INTEGER NOT NULL,
  match_json TEXT NOT NULL,
  library_id INTEGER NOT NULL REFERENCES library(id)
) STRICT;

-- One row per video for ever. A deleted video keeps its row, so it is never fetched again by
-- accident and its episode number is never given to another.
CREATE TABLE item (
  id           INTEGER PRIMARY KEY,
  extractor    TEXT NOT NULL,
  video_id     TEXT NOT NULL,
  title        TEXT NOT NULL,
  channel      TEXT NOT NULL,
  published_at INTEGER,
  live_status  TEXT NOT NULL,
  media_json   TEXT NOT NULL,           -- the whole model.Media
  state        TEXT NOT NULL,
  library_id   INTEGER REFERENCES library(id) ON DELETE SET NULL,
  rule_id      INTEGER,                 -- the rule that chose the library; it may be gone since
  route_reason TEXT NOT NULL,
  series_key   TEXT,
  season       INTEGER,
  episode      INTEGER,
  created_at   INTEGER NOT NULL,
  updated_at   INTEGER NOT NULL,
  UNIQUE (extractor, video_id)
) STRICT;
CREATE UNIQUE INDEX item_episode ON item(series_key, season, episode) WHERE episode IS NOT NULL;
CREATE INDEX item_state ON item(state, id);

-- The folder a series was given first. It never changes, even if the channel is renamed.
CREATE TABLE show_folder (
  library_id INTEGER NOT NULL REFERENCES library(id) ON DELETE CASCADE,
  series_key TEXT NOT NULL,
  folder     TEXT NOT NULL,
  folder_key TEXT NOT NULL,             -- lower case, because SMB clients ignore case
  PRIMARY KEY (library_id, series_key),
  UNIQUE (library_id, folder_key)
) STRICT;

CREATE TABLE file (
  id         INTEGER PRIMARY KEY,
  item_id    INTEGER NOT NULL REFERENCES item(id),
  library_id INTEGER NOT NULL REFERENCES library(id),
  rel_path   TEXT NOT NULL,
  kind       TEXT NOT NULL,
  size       INTEGER NOT NULL,
  profile_id INTEGER REFERENCES profile(id) ON DELETE SET NULL,
  UNIQUE (library_id, rel_path)
) STRICT;
CREATE INDEX file_item ON file(item_id);

CREATE TABLE job (
  id            INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id       INTEGER NOT NULL REFERENCES item(id),
  kind          TEXT NOT NULL,
  state         TEXT NOT NULL,
  priority      INTEGER NOT NULL,
  site          TEXT NOT NULL,
  attempt       INTEGER NOT NULL,
  run_after     INTEGER NOT NULL,
  profile_id    INTEGER REFERENCES profile(id) ON DELETE SET NULL, -- chosen for this download; else the library's
  lease_token   TEXT,
  lease_until   INTEGER,
  error_class   TEXT NOT NULL,
  error_text    TEXT NOT NULL,           -- a sentence for a person
  error_detail  TEXT NOT NULL,           -- yt-dlp's own words
  ytdlp_version TEXT NOT NULL,
  created_at    INTEGER NOT NULL,
  updated_at    INTEGER NOT NULL,
  CHECK ((state = 'running') = (lease_token IS NOT NULL)),
  CHECK ((state = 'running') = (lease_until IS NOT NULL))
) STRICT;
-- The database itself refuses a second running job for a site, and a second open job for a video.
CREATE UNIQUE INDEX job_one_per_site ON job(site) WHERE state = 'running';
CREATE UNIQUE INDEX job_one_open_per_item ON job(item_id) WHERE state IN ('queued', 'running', 'waiting', 'needs_user');
CREATE INDEX job_next ON job(state, run_after);

-- Progress of files being moved into a library. A row means some may already have moved.
CREATE TABLE filing_journal (
  job_id     INTEGER PRIMARY KEY REFERENCES job(id),
  entry      BLOB NOT NULL,
  updated_at INTEGER NOT NULL
) STRICT;

CREATE TABLE cookie (
  id         INTEGER PRIMARY KEY,
  site       TEXT NOT NULL UNIQUE,
  path       TEXT NOT NULL,
  last_ok_at INTEGER
) STRICT;

-- A site that asked dlish to slow down. None of its jobs start before the time given.
CREATE TABLE site_pause (
  site  TEXT PRIMARY KEY,
  until INTEGER NOT NULL
) STRICT;

CREATE TABLE account (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  username      TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  updated_at    INTEGER NOT NULL
) STRICT;

CREATE TABLE session (
  token_hash BLOB PRIMARY KEY,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
) STRICT;

CREATE TABLE setting (
  name  TEXT PRIMARY KEY,
  value TEXT NOT NULL
) STRICT;
