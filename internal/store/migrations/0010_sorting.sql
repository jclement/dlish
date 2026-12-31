-- These belong to Watch. The library folders and file names never depend on them.
CREATE TABLE video_group (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  name_key TEXT NOT NULL UNIQUE,
  place INTEGER NOT NULL
) STRICT;

CREATE TABLE shelf (
  item_id INTEGER PRIMARY KEY REFERENCES item(id) ON DELETE CASCADE,
  group_id INTEGER REFERENCES video_group(id) ON DELETE SET NULL,
  archived_at INTEGER
) STRICT;

CREATE TABLE show_shelf (
  library_id INTEGER NOT NULL,
  series_key TEXT NOT NULL,
  group_id INTEGER REFERENCES video_group(id) ON DELETE SET NULL,
  archived_at INTEGER,
  PRIMARY KEY (library_id, series_key),
  FOREIGN KEY (library_id, series_key) REFERENCES show_folder(library_id, series_key) ON DELETE CASCADE
) STRICT;
