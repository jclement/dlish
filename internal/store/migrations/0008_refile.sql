-- One confirmed list at a time. Keep the old names through the commit so
-- a restart can finish removing the originals without guessing their names.
CREATE TABLE refile (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  item_id INTEGER NOT NULL UNIQUE,
  source INTEGER REFERENCES library(id),
  target INTEGER REFERENCES library(id),
  title TEXT NOT NULL,
  plan BLOB NOT NULL,
  journal BLOB,
  give_up INTEGER NOT NULL DEFAULT 0,
  started INTEGER NOT NULL DEFAULT 0,
  retry_at INTEGER NOT NULL DEFAULT 0,
  problem TEXT NOT NULL DEFAULT '',
  recorded INTEGER NOT NULL DEFAULT 0,
  outcome TEXT NOT NULL DEFAULT ''
) STRICT;
CREATE INDEX refile_waiting ON refile(seq) WHERE outcome = '';

-- Only a successful mkdir proves that an empty folder is ours.
CREATE TABLE made_folder (
  library_id INTEGER NOT NULL REFERENCES library(id) ON DELETE CASCADE,
  rel_path TEXT NOT NULL,
  identity TEXT NOT NULL,
  PRIMARY KEY(library_id, rel_path)
) STRICT, WITHOUT ROWID;
CREATE INDEX refile_file_size ON file(size);
CREATE INDEX refile_show_size ON show_file(size);
