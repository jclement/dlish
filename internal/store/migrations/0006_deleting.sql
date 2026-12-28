-- Deleting whole shows and many videos at once.

-- Files that belong to a show and not to one of its videos (tvshow.nfo, poster, fanart), if dlish wrote them.
-- Those from before dlish noted it are not here, so they are never deleted.
CREATE TABLE show_file (
  library_id  INTEGER NOT NULL REFERENCES library(id) ON DELETE CASCADE,
  rel_path    TEXT NOT NULL,
  series_key  TEXT NOT NULL,
  kind        TEXT NOT NULL,
  size        INTEGER NOT NULL,
  modified_at INTEGER,                   -- as read from the disk after filing
  PRIMARY KEY (library_id, rel_path)
) STRICT, WITHOUT ROWID;
CREATE INDEX show_file_series ON show_file(library_id, series_key);

-- What a person agreed to delete. It is done one video at a time, and goes on after a restart. The rows stay
-- until all are done, so that progress can be shown, and those that need explaining until a person has read it.
CREATE TABLE deletion_item (
  item_id    INTEGER PRIMARY KEY REFERENCES item(id) ON DELETE CASCADE,
  outcome    TEXT NOT NULL DEFAULT '',   -- empty while it waits, else store.Outcome
  with_files INTEGER NOT NULL,           -- 1 if the person was told that files of it go. Without that none does
  arrived_at INTEGER                     -- the item's then. Another one now means that it was fetched again since
) STRICT;
CREATE INDEX deletion_waiting ON deletion_item(item_id) WHERE outcome = '';

-- Subscriptions that ended with it, for the report to someone who stops it half way.
CREATE TABLE deletion_end (
  show_id INTEGER PRIMARY KEY REFERENCES show(id) ON DELETE CASCADE
) STRICT;

-- Shows whose own files go once no video of theirs is left.
CREATE TABLE deletion_show (
  library_id INTEGER NOT NULL REFERENCES library(id) ON DELETE CASCADE,
  series_key TEXT NOT NULL,
  PRIMARY KEY (library_id, series_key)
) STRICT, WITHOUT ROWID;
