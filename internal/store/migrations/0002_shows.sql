-- Whole channels and playlists. A show is one someone added as a whole, once or as a subscription.

CREATE TABLE show (
  id            INTEGER PRIMARY KEY,
  extractor     TEXT NOT NULL,
  source_id     TEXT NOT NULL,           -- the site's lasting ID, or the address where it has none
  source        TEXT NOT NULL,           -- channel or playlist
  url           TEXT NOT NULL,
  site          TEXT NOT NULL,
  title         TEXT NOT NULL,
  channel       TEXT NOT NULL,
  channel_id    TEXT NOT NULL,
  thumbnail     TEXT NOT NULL,
  library_id    INTEGER REFERENCES library(id) ON DELETE SET NULL,
  profile_id    INTEGER REFERENCES profile(id) ON DELETE SET NULL, -- else the library's
  subscribed    INTEGER NOT NULL,        -- 0 after "download once" or unsubscribing
  paused        INTEGER NOT NULL,
  since         INTEGER,                 -- checks leave out videos published before this
  next_check_at INTEGER,
  checked_at    INTEGER,                 -- the last check that worked
  listed_at     INTEGER,                 -- the last one that read a listing, not only a feed
  problem       TEXT NOT NULL,           -- why the last check failed; a sentence for a person
  -- 1 if only new videos were wanted while the site listed none: the first ones it lists are not new
  unlisted      INTEGER NOT NULL DEFAULT 0,
  -- a site that wants a signed-in account: the show's downloads from it wait for a person
  login_site    TEXT NOT NULL DEFAULT '',
  created_at    INTEGER NOT NULL,
  UNIQUE (extractor, source_id)
) STRICT;
CREATE INDEX show_due ON show(next_check_at) WHERE subscribed = 1 AND paused = 0;

-- What a show's site listed, by the identity in the listing. An entry nobody chose has no item. It is
-- kept so that later checks know it is not new.
CREATE TABLE show_entry (
  show_id   INTEGER NOT NULL REFERENCES show(id),
  entry_key TEXT NOT NULL,               -- extractor, a space, and the video's ID
  item_id   INTEGER REFERENCES item(id),
  PRIMARY KEY (show_id, entry_key)
) STRICT, WITHOUT ROWID;
CREATE INDEX show_entry_key ON show_entry(entry_key);
CREATE INDEX show_entry_item ON show_entry(item_id);

-- How a series is numbered, fixed when its first episode gets a number: by date, or by the site.
CREATE TABLE series (
  series_key TEXT PRIMARY KEY,
  numbering  TEXT NOT NULL
) STRICT;
INSERT INTO series (series_key, numbering)
  SELECT DISTINCT series_key, 'date' FROM item WHERE episode IS NOT NULL;

-- The show that files the item. Others that list it only have an entry.
ALTER TABLE item ADD COLUMN show_id INTEGER REFERENCES show(id);
-- 0 until the video's own page was read. A listing knows little more than its title.
ALTER TABLE item ADD COLUMN detailed INTEGER NOT NULL DEFAULT 1;
-- Leave the video out if its page shows that it was published before this.
ALTER TABLE item ADD COLUMN not_before INTEGER;
