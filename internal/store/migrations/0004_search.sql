-- Words are found whatever their accents and endings: "cafes" finds "café".

-- The words of both indexes below as they are written. The indexes hold only stems ("univers"), where a word
-- that is still being typed ("universi") finds nothing; here it finds the words that begin with it. A
-- passage has its ID, and a video its ID below zero.
CREATE VIRTUAL TABLE word_search USING fts5(text, content = '', contentless_delete = 1, detail = none,
  tokenize = 'unicode61 remove_diacritics 2');
CREATE VIRTUAL TABLE word_list USING fts5vocab(word_search, row);

-- Titles, channels and descriptions. The triggers keep it true, so it is never behind. A description may not
-- hold the marks that stand around found words, characters 2 and 3.
CREATE VIRTUAL TABLE video_search USING fts5(title, channel, description, tokenize = 'porter unicode61 remove_diacritics 2');
INSERT INTO video_search (rowid, title, channel, description)
  SELECT id, title, channel, replace(replace(COALESCE(json_extract(media_json, '$.Description'), ''), char(2), ' '), char(3), ' ') FROM item;
INSERT INTO word_search (rowid, text) SELECT -rowid, title || ' ' || channel || ' ' || description FROM video_search;
CREATE TRIGGER video_search_insert AFTER INSERT ON item BEGIN
  INSERT INTO video_search (rowid, title, channel, description)
    VALUES (NEW.id, NEW.title, NEW.channel, replace(replace(COALESCE(json_extract(NEW.media_json, '$.Description'), ''), char(2), ' '), char(3), ' '));
  INSERT INTO word_search (rowid, text)
    SELECT -rowid, title || ' ' || channel || ' ' || description FROM video_search WHERE rowid = NEW.id;
END;
CREATE TRIGGER video_search_update AFTER UPDATE OF title, channel, media_json ON item BEGIN
  UPDATE video_search SET title = NEW.title, channel = NEW.channel,
    description = replace(replace(COALESCE(json_extract(NEW.media_json, '$.Description'), ''), char(2), ' '), char(3), ' ') WHERE rowid = NEW.id;
  DELETE FROM word_search WHERE rowid = -NEW.id;
  INSERT INTO word_search (rowid, text)
    SELECT -rowid, title || ' ' || channel || ' ' || description FROM video_search WHERE rowid = NEW.id;
END;
-- A new item may get the ID of one that is gone.
CREATE TRIGGER video_search_delete AFTER DELETE ON item BEGIN
  DELETE FROM video_search WHERE rowid = OLD.id;
  DELETE FROM word_search WHERE rowid = -OLD.id;
END;

-- What is said in a video, read from the files on disk by internal/indexer. A passage is a few lines, so
-- that words on either side of a line break are found together.
CREATE TABLE passage (
  id      INTEGER PRIMARY KEY,
  item_id INTEGER NOT NULL REFERENCES item(id) ON DELETE CASCADE,
  kind    TEXT NOT NULL,                 -- chapter or subtitle
  starts  TEXT NOT NULL,                 -- when each line begins, in milliseconds
  text    TEXT NOT NULL                  -- the lines
) STRICT;
CREATE INDEX passage_item ON passage(item_id);
CREATE VIRTUAL TABLE passage_search USING fts5(text, content = 'passage', content_rowid = 'id',
  tokenize = 'porter unicode61 remove_diacritics 2');
CREATE TRIGGER passage_insert AFTER INSERT ON passage BEGIN
  INSERT INTO passage_search (rowid, text) VALUES (NEW.id, NEW.text);
  INSERT INTO word_search (rowid, text) VALUES (NEW.id, NEW.text);
END;
CREATE TRIGGER passage_delete AFTER DELETE ON passage BEGIN
  INSERT INTO passage_search (passage_search, rowid, text) VALUES ('delete', OLD.id, OLD.text);
  DELETE FROM word_search WHERE rowid = OLD.id;
END;

-- The videos whose files were read. Other files mean reading again.
CREATE TABLE passages_read (
  item_id INTEGER PRIMARY KEY REFERENCES item(id) ON DELETE CASCADE,
  tries   INTEGER NOT NULL,              -- how often a file of it could not be read
  next_at INTEGER                        -- when to try again; NULL if it was read, or was tried often enough
) STRICT;
CREATE TRIGGER file_insert_unread AFTER INSERT ON file BEGIN
  DELETE FROM passages_read WHERE item_id = NEW.item_id;
END;
CREATE TRIGGER file_delete_unread AFTER DELETE ON file BEGIN
  DELETE FROM passages_read WHERE item_id = OLD.item_id;
  DELETE FROM passage WHERE item_id = OLD.item_id;
END;
