-- Getting subtitles for videos that are already filed.

-- What a job of the kind 'subtitles' is to fetch: languages as in a profile, and 1 if machine-made ones will do.
ALTER TABLE job ADD COLUMN sub_langs TEXT NOT NULL DEFAULT '[]';
ALTER TABLE job ADD COLUMN auto_subs INTEGER NOT NULL DEFAULT 0;

-- Languages a site had no subtitles in when dlish asked, so that asking for every video passes over this one.
-- auto is 1 if machine-made ones would have done.
CREATE TABLE no_subtitles (
  item_id INTEGER NOT NULL REFERENCES item(id) ON DELETE CASCADE,
  lang    TEXT NOT NULL,
  auto    INTEGER NOT NULL,
  PRIMARY KEY (item_id, lang)
) STRICT, WITHOUT ROWID;

-- What a refusal means for the searches of a site. None starts before the time given. goes_last is 1 once the whole
-- site refused: until a search is answered again, downloads that can run go before all of them.
CREATE TABLE subtitles_pause (
  site      TEXT PRIMARY KEY,
  until     INTEGER NOT NULL,
  goes_last INTEGER NOT NULL
) STRICT;

-- Machine-made subtitles lost a line after every silence when they were read before, so all are read again.
DELETE FROM passages_read WHERE item_id IN (SELECT item_id FROM file WHERE kind = 'subtitle');

-- A video that is not on disk any more needs no subtitles. A job that runs, or that began to file some, finds out
-- by itself.
CREATE TRIGGER subtitles_drop AFTER UPDATE OF state ON item WHEN OLD.state = 'have' AND NEW.state <> 'have' BEGIN
  UPDATE job SET state = 'cancelled', error_class = 'cancelled', updated_at = NEW.updated_at
    WHERE item_id = NEW.id AND kind = 'subtitles' AND state IN ('queued', 'waiting', 'needs_user')
      AND NOT EXISTS (SELECT 1 FROM filing_journal WHERE job_id = job.id);
END;
