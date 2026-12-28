-- The address may contain a token. Keep it in the private database only.
CREATE TABLE webhook (
  id INTEGER PRIMARY KEY CHECK(id=1),
  address TEXT NOT NULL DEFAULT '',
  origin TEXT NOT NULL DEFAULT '',
  format TEXT NOT NULL DEFAULT 'json',
  problems INTEGER NOT NULL DEFAULT 1,
  videos INTEGER NOT NULL DEFAULT 0,
  failure TEXT NOT NULL DEFAULT '',
  generation INTEGER NOT NULL DEFAULT 0,
  disks TEXT NOT NULL DEFAULT ''
) STRICT;
INSERT INTO webhook(id) VALUES(1);

-- A successful delivery starts a separate wait for each kind of message.
CREATE TABLE notice_sent (
  event TEXT PRIMARY KEY,
  sent INTEGER NOT NULL
) STRICT;

-- Record transitions in the transaction that caused them. Old rows and
-- imported files never pass through download completion.
CREATE TABLE notice (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  event TEXT NOT NULL,
  message TEXT NOT NULL,
  source TEXT, -- a problem can clear while waiting for delivery
  created INTEGER NOT NULL DEFAULT (unixepoch()),
  attempts INTEGER NOT NULL DEFAULT 0,
  retry INTEGER NOT NULL DEFAULT 0
) STRICT;

CREATE INDEX notice_source ON notice(source) WHERE source IS NOT NULL;

CREATE TRIGGER notice_video AFTER UPDATE OF state ON job
WHEN new.kind='download' AND new.state='done' AND old.state<>'done'
 AND (SELECT address<>'' AND videos FROM webhook)
BEGIN
  INSERT INTO notice(event,message) SELECT 'video',substr(title,1,200) FROM item WHERE id=new.item_id;
END;

-- A retry is not a recovery. Remember the first failure until completion
-- or cancellation, even after its notification has gone.
CREATE TABLE notified_job (id INTEGER PRIMARY KEY REFERENCES job(id) ON DELETE CASCADE) STRICT;
-- Keep this exclusion in step with isNoted in jobs.go.
CREATE VIEW attention_job AS
  SELECT id FROM job WHERE state='needs_user' AND NOT (
    kind='download' AND error_class='members_only' AND priority<0
    AND EXISTS (SELECT 1 FROM item JOIN show ON show.id=item.show_id
                WHERE item.id=job.item_id AND show.subscribed=1));
INSERT INTO notified_job SELECT id FROM attention_job;
CREATE TRIGGER notice_job AFTER UPDATE OF state ON job
WHEN new.state='needs_user' AND EXISTS(SELECT 1 FROM attention_job WHERE id=new.id)
 AND NOT EXISTS(SELECT 1 FROM notified_job WHERE id=new.id)
BEGIN
  INSERT INTO notified_job VALUES(new.id);
  INSERT INTO notice(event,source,message)
    SELECT 'problem','job:'||new.id,'Download needs attention: '||substr(title,1,200) FROM item
    WHERE id=new.item_id AND (SELECT address<>'' AND problems FROM webhook);
END;
CREATE TRIGGER notice_finished AFTER UPDATE OF state ON job WHEN new.state IN ('done','cancelled')
BEGIN
  DELETE FROM notified_job WHERE id=new.id;
END;

CREATE TRIGGER notice_job_cleared AFTER DELETE ON notified_job
BEGIN
  DELETE FROM notice WHERE source='job:'||old.id;
END;

-- Existing failures stay quiet until a successful check.
ALTER TABLE show ADD COLUMN check_alert INTEGER NOT NULL DEFAULT 0;
UPDATE show SET check_alert=1 WHERE problem<>'';
CREATE TRIGGER notice_show AFTER UPDATE OF problem ON show
WHEN new.subscribed AND new.problem<>'' AND new.check_alert AND (old.problem='' OR NOT old.check_alert)
 AND (SELECT address<>'' AND problems FROM webhook)
BEGIN
  INSERT INTO notice(event,source,message) VALUES('problem','show:'||new.id,'Cannot check subscription: '||substr(new.title,1,200));
END;

CREATE TRIGGER notice_checked AFTER UPDATE OF problem ON show WHEN old.problem<>'' AND new.problem=''
BEGIN
  DELETE FROM notice WHERE source='show:'||new.id;
END;

ALTER TABLE refile ADD COLUMN notified INTEGER NOT NULL DEFAULT 0;
UPDATE refile SET notified=1 WHERE retry_at>0;
CREATE TRIGGER notice_move AFTER UPDATE OF retry_at ON refile
WHEN new.retry_at>0 AND NOT new.notified AND new.outcome=''
BEGIN
  UPDATE refile SET notified=1 WHERE seq=new.seq;
  INSERT INTO notice(event,source,message) SELECT 'problem','move:'||new.seq,'Move paused: '||substr(new.title,1,200)
    WHERE (SELECT address<>'' AND problems FROM webhook);
END;

CREATE TRIGGER notice_moved AFTER UPDATE OF outcome ON refile WHEN new.outcome<>''
BEGIN
  DELETE FROM notice WHERE source='move:'||new.seq;
END;
CREATE TRIGGER notice_move_removed AFTER DELETE ON refile
BEGIN
  DELETE FROM notice WHERE source='move:'||old.seq;
END;

INSERT OR IGNORE INTO setting(name,value) VALUES('ytdlp_problem','');
CREATE TRIGGER notice_update AFTER UPDATE OF value ON setting
WHEN new.name='ytdlp_problem' AND old.value='' AND new.value<>'' AND (SELECT address<>'' AND problems FROM webhook)
BEGIN
  INSERT INTO notice(event,source,message) VALUES('problem','update','Check the yt-dlp update or rollback in Settings.');
END;

CREATE TRIGGER notice_updated AFTER UPDATE OF value ON setting
WHEN new.name='ytdlp_problem' AND new.value=''
BEGIN
  DELETE FROM notice WHERE source='update';
END;
