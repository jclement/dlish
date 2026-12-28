// Deleting videos, for a person or because a subscription keeps only its newest.
//
// A video is marked as deleted first and its files go afterwards, so its file records are what is left
// to do. A crash in between loses nothing: see BuriedItems. This file changes no disk.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Keep limits what a subscription holds on to. Zero means no limit.
type Keep struct {
	Last int // its newest videos, by the day they were published
	Days int // since a video arrived
	// Unwatched lets the limits delete videos that nobody has watched here. Without it those stay.
	Unwatched bool
}

// justWatched is how long after someone last watched or marked a video no limit deletes it. It counts as
// watched before its end, and may be playing still.
const justWatched = 24 * time.Hour

// IsZero reports whether everything is kept.
func (k Keep) IsZero() bool { return k.Last <= 0 && k.Days <= 0 }

// Excess is what a limit would delete.
type Excess struct {
	Items int
	Bytes int64
}

// spare selects the videos of a show beyond its limits that nothing else wants: they came from this
// subscription, nobody asked for them, no other show does, and dlish itself wrote the file. Those that
// nobody has watched stay too, unless the limits say otherwise. Those on a disk that is away wait until
// it is back.
func spare(show Show, now time.Time, away []int64) (query string, args []any) {
	query = `WITH mine AS (SELECT id, arrived_at,
			ROW_NUMBER() OVER (ORDER BY COALESCE(published_at, created_at) DESC, id DESC) AS place
		FROM item WHERE state = 'have' AND id IN (SELECT item_id FROM show_entry WHERE show_id = ? AND wanted = 1))
	SELECT mine.id, (SELECT COALESCE(SUM(size), 0) FROM file WHERE item_id = mine.id)
	FROM mine JOIN item ON item.id = mine.id JOIN show ON show.id = item.show_id
	WHERE show.id = ? AND item.asked = 0 AND item.created_at >= show.subscribed_at
		AND (? > 0 AND mine.place > ? OR ? > 0 AND mine.arrived_at < ?)
		AND (? OR EXISTS (SELECT 1 FROM watch WHERE item_id = mine.id AND watched_at IS NOT NULL))
		AND NOT EXISTS (SELECT 1 FROM watch WHERE item_id = mine.id AND updated_at > ?)
		AND NOT EXISTS (SELECT 1 FROM show_entry WHERE item_id = mine.id AND show_id <> show.id AND wanted = 1)
		AND NOT EXISTS (SELECT 1 FROM job WHERE item_id = mine.id AND state IN ('queued', 'running', 'waiting', 'needs_user'))
		AND NOT EXISTS (SELECT 1 FROM file WHERE item_id = mine.id AND (found <> 0 AND kind = 'media' OR library_id IN (` +
		placeholders(len(away)) + `)))`
	args = []any{show.ID, show.ID, show.Keep.Last, show.Keep.Last, show.Keep.Days, now.AddDate(0, 0, -show.Keep.Days).UnixMilli(),
		show.Keep.Unwatched, now.Add(-justWatched).UnixMilli()}
	for _, id := range away {
		args = append(args, id)
	}
	return query, args
}

func findSpare(ctx context.Context, q querier, show Show, now time.Time, away []int64) (ids []int64, excess Excess, err error) {
	if show.Keep.IsZero() {
		return nil, excess, nil
	}
	query, args := spare(show, now, away)
	rows, err := q.QueryContext(ctx, query, args...)
	ids, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var size int64
		err = row.Scan(&id, &size)
		excess.Items, excess.Bytes = excess.Items+1, excess.Bytes+size
		return id, err
	})
	return ids, excess, err
}

// CountExcess says what a limit would delete from a subscription now, without changing anything.
func (s *Store) CountExcess(ctx context.Context, show Show) (Excess, error) {
	_, excess, err := findSpare(ctx, s.db, show, s.now(), nil)
	if err != nil {
		return excess, fmt.Errorf("counting what subscription %d would delete: %w", show.ID, err)
	}
	return excess, nil
}

// Expire marks as deleted what a subscription no longer keeps, and returns those videos. One that is
// paused or has ended deletes nothing, and neither does it touch videos in the libraries away. Without
// useDays only the number of videos counts.
func (s *Store) Expire(ctx context.Context, showID int64, away []int64, useDays bool) (ids []int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		show, err := scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id = ?", showID))
		if err != nil || !show.Subscribed || show.Paused {
			return err
		}
		if !useDays {
			show.Keep.Days = 0
		}
		if ids, _, err = findSpare(ctx, tx, show, s.now(), away); err != nil {
			return err
		}
		for _, id := range ids {
			if err := s.bury(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("expiring videos of subscription %d: %w", showID, err)
	}
	return ids, nil
}

// HasRoom reports whether a video would be among those a subscription keeps, going by its date. A
// download that would be deleted at once is not worth starting.
func (s *Store) HasRoom(ctx context.Context, show Show, item Item) (bool, error) {
	if show.Keep.Last <= 0 {
		return true, nil
	}
	date, newer := item.episodeDate(), 0
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM item WHERE state = 'have' AND id <> ? AND COALESCE(published_at, created_at) > ?
		AND id IN (SELECT item_id FROM show_entry WHERE show_id = ? AND wanted = 1)`, item.ID, date.UnixMilli(), show.ID).Scan(&newer); err != nil {
		return false, fmt.Errorf("counting newer videos of show %d: %w", show.ID, err)
	}
	return newer < show.Keep.Last, nil
}

// ShowsWanting returns the shows that want an item, rather than only list it.
func (s *Store) ShowsWanting(ctx context.Context, itemID int64) ([]Show, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+showColumns+` FROM show
		WHERE id IN (SELECT show_id FROM show_entry WHERE item_id = ? AND wanted = 1)`, itemID)
	shows, err := collect(rows, err, scanShow)
	if err != nil {
		return nil, fmt.Errorf("looking for the shows of item %d: %w", itemID, err)
	}
	return shows, nil
}

// ---- Tombstones ----

// DeleteItem turns an item into a tombstone. Its files stay on record until ForgetFiles.
func (s *Store) DeleteItem(ctx context.Context, id int64) error {
	err := s.changeItem(ctx, id, func(tx *sql.Tx, _ Item) error { return s.bury(ctx, tx, id) })
	if err != nil {
		return fmt.Errorf("deleting item %d: %w", id, err)
	}
	return nil
}

// bury also forgets how far the video was watched, so that it starts afresh if someone asks for it again.
func (s *Store) bury(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM watch WHERE item_id = ?", id); err != nil {
		return err
	}
	return execOne(ctx, tx, "UPDATE item SET state = 'deleted', updated_at = ? WHERE id = ? AND state <> 'deleted'",
		s.now().UnixMilli(), id)
}

// BuriedItems returns deleted videos whose files are still on record, and so may still be on disk.
func (s *Store) BuriedItems(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT item.id FROM item JOIN file ON file.item_id = item.id WHERE state = 'deleted'")
	ids, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for files to delete: %w", err)
	}
	return ids, nil
}

// ForgetFiles drops the records of a deleted video's files, once they are gone or given up.
func (s *Store) ForgetFiles(ctx context.Context, itemID int64) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM file WHERE item_id = (SELECT id FROM item WHERE id = ? AND state = 'deleted')", itemID); err != nil {
		return fmt.Errorf("forgetting the files of item %d: %w", itemID, err)
	}
	return nil
}

// Tombstone names a video that is not fetched again.
type Tombstone struct {
	Extractor, VideoID, Title string
	State                     model.ItemState
}

// ListTombstones returns every deleted or ignored video, in the order they were first seen.
func (s *Store) ListTombstones(ctx context.Context) ([]Tombstone, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT extractor, video_id, title, state FROM item WHERE state IN ('deleted', 'ignored') ORDER BY id")
	found, err := collect(rows, err, func(row scanner) (one Tombstone, err error) {
		err = row.Scan(&one.Extractor, &one.VideoID, &one.Title, &one.State)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing deleted videos: %w", err)
	}
	return found, nil
}
