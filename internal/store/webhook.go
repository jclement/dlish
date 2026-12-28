package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Webhook is private. Only the owner's choice of format and events is public.
type Webhook struct {
	Address, Origin, Format, Failure string
	Problems, Videos                 bool
	Generation                       int64
	Disks                            string
}

func webhook(ctx context.Context, q querier) (Webhook, error) {
	var h Webhook
	err := q.QueryRowContext(ctx, "SELECT address,origin,format,problems,videos,failure,generation,disks FROM webhook").Scan(&h.Address, &h.Origin, &h.Format, &h.Problems, &h.Videos, &h.Failure, &h.Generation, &h.Disks)
	return h, err
}

func (s *Store) Webhook(ctx context.Context) (Webhook, error) { return webhook(ctx, s.db) }

// Do not forward a previous destination's backlog to a new address.
func (s *Store) SaveWebhook(ctx context.Context, h Webhook) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		old, err := webhook(ctx, tx)
		if err != nil {
			return err
		}
		if old.Generation != h.Generation {
			return ErrInUse
		}
		if _, err = tx.ExecContext(ctx, `DELETE FROM notice WHERE ? OR (event='problem' AND NOT ?) OR (event='video' AND NOT ?)`, old.Address != h.Address, h.Problems, h.Videos); err != nil {
			return err
		}
		if old.Address != h.Address {
			if _, err := tx.ExecContext(ctx, "DELETE FROM notice_sent"); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE webhook SET address=?,origin=?,format=?,problems=?,videos=?,failure='',generation=generation+1,disks=?`, h.Address, h.Origin, h.Format, h.Problems, h.Videos, h.Disks)
		return err
	})
}

// Disk health is known only after the queue's first check. An empty string
// means unknown, unlike [] which means all disks were present.
func (s *Store) NoticeDisks(ctx context.Context, h Webhook, disks string) error {
	if disks == "" || disks == h.Disks {
		return nil
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if err := execOne(ctx, tx, "UPDATE webhook SET disks=? WHERE generation=? AND disks=?", disks, h.Generation, h.Disks); err != nil {
			return err
		}
		if h.Disks == "" {
			return nil
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM notice WHERE source IN (
			SELECT 'disk:'||value FROM json_each(?) EXCEPT SELECT 'disk:'||value FROM json_each(?))`, h.Disks, disks); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO notice(event,source,message)
			SELECT 'problem','disk:'||id,'Check the disk for '||substr(name,1,200)||'.' FROM library
			WHERE id IN (SELECT value FROM json_each(?) EXCEPT SELECT value FROM json_each(?))`, disks, h.Disks)
		return err
	})
}

type Notice struct {
	Event           string
	Messages        []string
	Count, Attempts int
	Last, Created   int64
}

// Gather new arrivals with any retry. Only a successful POST starts the
// fifteen-minute wait. The two kinds of message never hold each other up.
func (s *Store) NextNotice(ctx context.Context, h Webhook, now time.Time) (Notice, error) {
	var n Notice
	var messages string
	// A clock correction can put any recorded action in the future.
	// Ignore a wait that exceeds the longest possible delay.
	err := s.db.QueryRowContext(ctx, `WITH ranked AS (
		SELECT *,row_number() OVER (PARTITION BY event ORDER BY id) AS position FROM notice
		WHERE (SELECT generation FROM webhook)=?
	)
	SELECT event,json_group_array(substr(message,1,170) ORDER BY id) FILTER (WHERE position<=5),
		count(*),max(attempts),max(id),min(min(created),?2)
	FROM ranked LEFT JOIN notice_sent USING(event)
	GROUP BY event HAVING (min(created)>?2 OR min(created)+30<=?2)
		AND coalesce(max(sent+900) FILTER (WHERE sent<=?2),0)<=?2
		AND coalesce(max(retry) FILTER (WHERE retry<=?2+3600),0)<=?2
	ORDER BY min(id) LIMIT 1`, h.Generation, now.Unix()).Scan(&n.Event, &messages, &n.Count, &n.Attempts, &n.Last, &n.Created)
	if errors.Is(err, sql.ErrNoRows) {
		return Notice{}, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(messages), &n.Messages)
	}
	return n, err
}

// A successful test also clears the warning, without acknowledging pending notices.
func (s *Store) ClearWebhookFailure(ctx context.Context, h Webhook) error {
	_, err := s.db.ExecContext(ctx, "UPDATE webhook SET failure='' WHERE generation=?", h.Generation)
	return err
}

// Leave arrivals during the POST for the next batch. Each row keeps its
// own attempt count even when it joins an older batch on a retry.
func (s *Store) FinishNotice(ctx context.Context, h Webhook, n Notice, failure string, now time.Time) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var current int64
		if err := tx.QueryRowContext(ctx, "SELECT generation FROM webhook").Scan(&current); err != nil || current != h.Generation {
			return err
		}
		if failure == "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM notice WHERE event=? AND id<=?", n.Event, n.Last); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE webhook SET failure=''"); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO notice_sent(event,sent) VALUES(?,?)", n.Event, now.Unix())
			return err
		}
		if n.Attempts >= 3 {
			warning := "Could not deliver a problem notification. dlish retries unresolved problems every hour. "
			if n.Event == "video" {
				warning = "Gave up after four tries. "
				if _, err := tx.ExecContext(ctx, "DELETE FROM notice WHERE event=? AND id<=? AND attempts>=3", n.Event, n.Last); err != nil {
					return err
				}
			}
			if _, err := tx.ExecContext(ctx, "UPDATE webhook SET failure=?", warning+failure); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `UPDATE notice SET attempts=attempts+1,
			retry=?+CASE attempts WHEN 0 THEN 60 WHEN 1 THEN 300 WHEN 2 THEN 1800 ELSE 3600 END
			WHERE event=? AND id<=?`, now.Unix(), n.Event, n.Last)
		return err
	})
}
