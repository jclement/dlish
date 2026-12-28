-- Deleting videos, leaving some of a subscription's out, and keeping only its newest.

-- What a subscription leaves out, as model.Skip in JSON.
ALTER TABLE show ADD COLUMN skip_json TEXT NOT NULL DEFAULT '{}';
-- How many of its videos it keeps, and for how many days. 0 is no limit.
ALTER TABLE show ADD COLUMN keep_last INTEGER NOT NULL DEFAULT 0;
ALTER TABLE show ADD COLUMN keep_days INTEGER NOT NULL DEFAULT 0;
-- 1 if those limits also delete videos that nobody has watched.
ALTER TABLE show ADD COLUMN delete_unwatched INTEGER NOT NULL DEFAULT 0;
-- When the present subscription began. Its limits never touch videos from before it.
ALTER TABLE show ADD COLUMN subscribed_at INTEGER;
UPDATE show SET subscribed_at = created_at WHERE subscribed = 1;
-- Addresses of a channel's pictures.
ALTER TABLE show ADD COLUMN poster TEXT NOT NULL DEFAULT '';
ALTER TABLE show ADD COLUMN fanart TEXT NOT NULL DEFAULT '';

-- 1 where the show wants the video, 0 where it only lists it.
ALTER TABLE show_entry ADD COLUMN wanted INTEGER NOT NULL DEFAULT 0;
UPDATE show_entry SET wanted = 1 WHERE item_id IS NOT NULL;
-- Where its listing put the video among the show's others: higher is newer. NULL if that is unclear.
ALTER TABLE show_entry ADD COLUMN place INTEGER;
-- Why the subscription left it out, as store.LeftOut. Empty if it did not.
ALTER TABLE show_entry ADD COLUMN left_out TEXT NOT NULL DEFAULT '';
-- A members-only video may become public. This is how often dlish has looked since, when it looks next,
-- and the store.Entry to add then, in JSON.
ALTER TABLE show_entry ADD COLUMN looks INTEGER NOT NULL DEFAULT 0;
ALTER TABLE show_entry ADD COLUMN look_at INTEGER;
ALTER TABLE show_entry ADD COLUMN entry_json TEXT NOT NULL DEFAULT '';

-- 1 if a person asked for this very video or list of videos. No subscription may then leave it out or
-- delete it.
ALTER TABLE item ADD COLUMN asked INTEGER NOT NULL DEFAULT 0;
UPDATE item SET asked = 1 WHERE show_id IS NULL OR show_id IN (SELECT id FROM show WHERE subscribed = 0)
  OR id IN (SELECT item_id FROM job WHERE priority >= 0);
-- When its files were last filed.
ALTER TABLE item ADD COLUMN arrived_at INTEGER;
UPDATE item SET arrived_at = updated_at WHERE state = 'have';

-- 1 if the file was in the library before dlish came to file it, so that it is not dlish's to delete.
-- 2 if nobody noted which: a person may delete it, but nothing does so by itself.
ALTER TABLE file ADD COLUMN found INTEGER NOT NULL DEFAULT 0;
UPDATE file SET found = 2;
-- When it was last changed, as read from the disk after filing. NULL if nobody noted it, and then no limit
-- deletes it.
ALTER TABLE file ADD COLUMN modified_at INTEGER;

-- A deleted video leaves the search. Its title comes back when someone asks for it again, and what is said
-- in it once it is on disk and was read again.
DELETE FROM video_search WHERE rowid IN (SELECT id FROM item WHERE state = 'deleted');
DELETE FROM word_search WHERE rowid IN (SELECT -id FROM item WHERE state = 'deleted');
CREATE TRIGGER video_search_bury AFTER UPDATE OF state ON item WHEN NEW.state = 'deleted' AND OLD.state <> 'deleted' BEGIN
  DELETE FROM video_search WHERE rowid = NEW.id;
  DELETE FROM word_search WHERE rowid = -NEW.id;
  DELETE FROM passage WHERE item_id = NEW.id;
  DELETE FROM passages_read WHERE item_id = NEW.id;
END;
CREATE TRIGGER video_search_restore AFTER UPDATE OF state ON item WHEN NEW.state <> 'deleted' AND OLD.state = 'deleted' BEGIN
  INSERT INTO video_search (rowid, title, channel, description)
    VALUES (NEW.id, NEW.title, NEW.channel, replace(replace(COALESCE(json_extract(NEW.media_json, '$.Description'), ''), char(2), ' '), char(3), ' '));
  INSERT INTO word_search (rowid, text)
    SELECT -rowid, title || ' ' || channel || ' ' || description FROM video_search WHERE rowid = NEW.id;
END;
