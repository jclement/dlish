-- What has been watched, and how far. A row exists once a video was started or marked.
CREATE TABLE watch (
  item_id     INTEGER PRIMARY KEY REFERENCES item(id) ON DELETE CASCADE,
  position_ms INTEGER NOT NULL,          -- where to go on; 0 means from the start
  watched_at  INTEGER,                   -- when it was last finished or marked as watched
  updated_at  INTEGER NOT NULL
) STRICT;

-- Browsing looks at every video at once. The index has all it needs, so it never reads media_json, which
-- holds whole descriptions. A generated column would not do: SQLite then reads the row all the same.
-- Durations inside media_json are nanoseconds.
ALTER TABLE item ADD COLUMN duration_ms INTEGER;
UPDATE item SET duration_ms = json_extract(media_json, '$.Duration') / 1000000;
CREATE TRIGGER item_duration_insert AFTER INSERT ON item BEGIN
  UPDATE item SET duration_ms = json_extract(NEW.media_json, '$.Duration') / 1000000 WHERE id = NEW.id;
END;
CREATE TRIGGER item_duration_update AFTER UPDATE OF media_json ON item BEGIN
  UPDATE item SET duration_ms = json_extract(NEW.media_json, '$.Duration') / 1000000 WHERE id = NEW.id;
END;
CREATE INDEX item_browse ON item(state, library_id, series_key, season, episode, updated_at, duration_ms, title, channel, published_at);
