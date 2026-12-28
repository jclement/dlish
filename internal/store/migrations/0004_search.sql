-- Words are found whatever their accents and endings: "cafes" finds "café".

-- Titles, channels and descriptions. The triggers keep it true, so it is never behind.
CREATE VIRTUAL TABLE video_search USING fts5(title, channel, description, tokenize = 'porter unicode61 remove_diacritics 2');
INSERT INTO video_search (rowid, title, channel, description)
  SELECT id, title, channel, COALESCE(json_extract(media_json, '$.Description'), '') FROM item;
CREATE TRIGGER video_search_insert AFTER INSERT ON item BEGIN
  INSERT INTO video_search (rowid, title, channel, description)
    VALUES (NEW.id, NEW.title, NEW.channel, COALESCE(json_extract(NEW.media_json, '$.Description'), ''));
END;
CREATE TRIGGER video_search_update AFTER UPDATE OF title, channel, media_json ON item BEGIN
  UPDATE video_search SET title = NEW.title, channel = NEW.channel,
    description = COALESCE(json_extract(NEW.media_json, '$.Description'), '') WHERE rowid = NEW.id;
END;

-- What is said in a video, read from the files on disk by internal/indexer. A passage is a few lines, so
-- that words on either side of a line break are found together.
CREATE TABLE passage (
  id      INTEGER PRIMARY KEY,
  item_id INTEGER NOT NULL REFERENCES item(id),
  kind    TEXT NOT NULL,                 -- chapter or subtitle
  starts  TEXT NOT NULL,                 -- when each line begins, in milliseconds
  text    TEXT NOT NULL                  -- the lines
) STRICT;
CREATE INDEX passage_item ON passage(item_id);
CREATE VIRTUAL TABLE passage_search USING fts5(text, content = 'passage', content_rowid = 'id',
  tokenize = 'porter unicode61 remove_diacritics 2');
CREATE TRIGGER passage_insert AFTER INSERT ON passage BEGIN
  INSERT INTO passage_search (rowid, text) VALUES (NEW.id, NEW.text);
END;
CREATE TRIGGER passage_delete AFTER DELETE ON passage BEGIN
  INSERT INTO passage_search (passage_search, rowid, text) VALUES ('delete', OLD.id, OLD.text);
END;

-- The videos whose files were read. Other files mean reading again.
CREATE TABLE passages_read (item_id INTEGER PRIMARY KEY REFERENCES item(id)) STRICT;
CREATE TRIGGER file_insert_unread AFTER INSERT ON file BEGIN
  DELETE FROM passages_read WHERE item_id = NEW.item_id;
END;
CREATE TRIGGER file_delete_unread AFTER DELETE ON file BEGIN
  DELETE FROM passages_read WHERE item_id = OLD.item_id;
  DELETE FROM passage WHERE item_id = OLD.item_id;
END;
