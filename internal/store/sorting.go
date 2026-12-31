// Groups and the archive belong to Watch. Nothing here changes a path.
package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

var ErrSort = errors.New("choose videos or shows and a change to make")

type VideoGroup struct {
	ID               int64
	Name             string
	Count, Unwatched int
}

type Groups struct {
	Groups             []VideoGroup
	Ungrouped, Archive VideoGroup
}

// Read the same cards as Watch, counting a show once but all its unwatched episodes.
func (s *Store) Groups(ctx context.Context, library int64) (Groups, error) {
	var out Groups
	rows, err := s.db.QueryContext(ctx, browseCards+`
 , totals AS (SELECT IIF(archived,-1,group_id) AS bucket, COUNT(*) AS n, SUM(IIF(counted_in_show,0,unwatched)) AS left
 FROM card GROUP BY bucket),
 names AS (SELECT id,name,place FROM video_group UNION ALL SELECT 0,'',0 UNION ALL SELECT -1,'',0)
 SELECT id,name,COALESCE(n,0),COALESCE(left,0) FROM names LEFT JOIN totals ON bucket=id ORDER BY place,id`, library, true)
	groups, err := collect(rows, err, func(row scanner) (g VideoGroup, err error) {
		err = row.Scan(&g.ID, &g.Name, &g.Count, &g.Unwatched)
		return
	})
	if err != nil {
		return out, err
	}
	for _, g := range groups {
		switch g.ID {
		case -1:
			out.Archive = g
		case 0:
			out.Ungrouped = g
		default:
			out.Groups = append(out.Groups, g)
		}
	}
	return out, nil
}

func (s *Store) SaveGroup(ctx context.Context, id int64, name string) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 60 {
		return 0, ErrSort
	}
	key := strings.ToLower(name)
	if id != 0 {
		return id, execOne(ctx, s.db, "UPDATE video_group SET name=?,name_key=? WHERE id=?", name, key, id)
	}
	err := s.db.QueryRowContext(ctx, "INSERT INTO video_group(name,name_key,place) SELECT ?,?,COALESCE(MAX(place),0)+1 FROM video_group RETURNING id", name, key).Scan(&id)
	return id, translate(err)
}

func (s *Store) DeleteGroup(ctx context.Context, id int64) error {
	return execOne(ctx, s.db, "DELETE FROM video_group WHERE id=?", id)
}

func (s *Store) OrderGroups(ctx context.Context, ids []int64) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, "SELECT id FROM video_group ORDER BY id")
		current, err := collect(rows, err, func(row scanner) (id int64, err error) { err = row.Scan(&id); return })
		if err != nil {
			return err
		}
		if !slices.Equal(current, slices.Sorted(slices.Values(ids))) {
			return ErrStale
		}
		for i, id := range ids {
			if err := execOne(ctx, tx, "UPDATE video_group SET place=? WHERE id=?", i+1, id); err != nil {
				return err
			}
		}
		return nil
	})
}

// SortState carries only the fields touched. Undoing a group change must
// never rewind a video being watched on another device. Zero clears a field.
type SortState struct {
	ItemID, LibraryID              int64
	Key                            string
	GroupID, ArchivedAt, UpdatedAt *int64
	PositionMS, WatchedAt          int64
}

type SortChange struct {
	ItemIDs           []int64
	Shows             []ShowPlace
	GroupID           *int64
	Archived, Watched *bool
	Restore           []SortState
}

func (s *Store) Sort(ctx context.Context, c SortChange) ([]SortState, error) {
	var before []SortState
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		changes, err := sortTargets(ctx, tx, c, now.UnixMilli())
		if err != nil {
			return err
		}
		returned := returns{}
		for _, next := range changes {
			old, err := applySort(ctx, tx, next, returned)
			if err != nil {
				return err
			}
			before = append(before, old)
		}
		return protectReturned(ctx, tx, returned, now)
	})
	if err != nil {
		return nil, translate(err)
	}
	return before, nil
}

// Expand a show only for watched marks. Its shelf applies to future episodes too.
func sortTargets(ctx context.Context, tx *sql.Tx, c SortChange, now int64) ([]SortState, error) {
	if len(c.Restore) > 0 {
		if len(c.ItemIDs)+len(c.Shows) > 0 || c.GroupID != nil || c.Watched != nil || c.Archived != nil {
			return nil, ErrSort
		}
		return c.Restore, nil
	}
	if len(c.ItemIDs)+len(c.Shows) == 0 || c.GroupID == nil && c.Watched == nil && c.Archived == nil {
		return nil, ErrSort
	}
	base := SortState{GroupID: c.GroupID}
	if c.Archived != nil {
		base.ArchivedAt = new(int64)
		if *c.Archived {
			*base.ArchivedAt = now
		}
	}
	var changes []SortState
	seen := map[ShowPlace]bool{}
	ids := map[int64]bool{}
	mark := func(id int64, one SortState) {
		if ids[id] {
			return
		}
		ids[id] = true
		one.ItemID = id
		if c.Watched != nil {
			one.UpdatedAt = &now
			if *c.Watched {
				one.WatchedAt = now
			}
		}
		changes = append(changes, one)
	}
	for _, id := range c.ItemIDs {
		if id <= 0 {
			return nil, ErrSort
		}
		mark(id, base)
	}
	for _, show := range c.Shows {
		if show.LibraryID <= 0 || show.SeriesKey == "" {
			return nil, ErrSort
		}
		if seen[show] {
			continue
		}
		seen[show] = true
		if c.Archived != nil || c.GroupID != nil {
			one := base
			one.LibraryID, one.Key = show.LibraryID, show.SeriesKey
			changes = append(changes, one)
		}
		if c.Watched != nil {
			rows, err := tx.QueryContext(ctx, `SELECT i.id FROM item i JOIN show_folder USING(library_id,series_key)
 WHERE library_id=? AND series_key=? AND state='have'`, show.LibraryID, show.SeriesKey)
			episodes, err := collect(rows, err, func(row scanner) (id int64, err error) { err = row.Scan(&id); return })
			if err != nil {
				return nil, err
			}
			if len(episodes) == 0 {
				return nil, ErrNotFound
			}
			for _, id := range episodes {
				mark(id, SortState{})
			}
		}
	}
	return changes, nil
}

func applySort(ctx context.Context, tx *sql.Tx, next SortState, returned returns) (SortState, error) {
	old := SortState{ItemID: next.ItemID, LibraryID: next.LibraryID, Key: next.Key}
	if next.GroupID == nil && next.ArchivedAt == nil && next.UpdatedAt == nil {
		return old, ErrSort
	}
	var group, archive, updated, watched, position, subscription int64
	var err error
	if next.ItemID > 0 && next.LibraryID == 0 && next.Key == "" {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(v.group_id,0),COALESCE(v.archived_at,0),COALESCE(i.show_id,0),
 COALESCE(w.updated_at,0),COALESCE(w.position_ms,0),COALESCE(w.watched_at,0)
 FROM item i LEFT JOIN shelf v ON v.item_id=i.id LEFT JOIN watch w ON w.item_id=i.id WHERE i.id=? AND i.state='have'`, next.ItemID).Scan(&group, &archive, &subscription, &updated, &position, &watched)
	} else if next.ItemID == 0 && next.LibraryID > 0 && next.Key != "" && next.UpdatedAt == nil {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(group_id,0),COALESCE(archived_at,0) FROM show_folder LEFT JOIN show_shelf USING(library_id,series_key)
 WHERE library_id=?1 AND series_key=?2 AND EXISTS(SELECT 1 FROM item WHERE library_id=?1 AND series_key=?2 AND state='have')`, next.LibraryID, next.Key).Scan(&group, &archive)
	} else {
		return old, ErrSort
	}
	if err != nil {
		return old, err
	}
	if next.UpdatedAt != nil {
		old.UpdatedAt, old.WatchedAt, old.PositionMS = &updated, watched, position
		if next.PositionMS < 0 || next.PositionMS > (1000*time.Hour).Milliseconds() || next.WatchedAt < 0 || *next.UpdatedAt < 0 {
			return old, ErrSort
		}
		if *next.UpdatedAt == 0 {
			_, err = tx.ExecContext(ctx, "DELETE FROM watch WHERE item_id=?", next.ItemID)
		} else {
			err = putWatch(ctx, tx, "position_ms=excluded.position_ms, watched_at=excluded.watched_at", next.ItemID, time.Duration(next.PositionMS)*time.Millisecond, nullID(next.WatchedAt), *next.UpdatedAt)
		}
		if err != nil {
			return old, err
		}
	}
	if next.GroupID == nil && next.ArchivedAt == nil {
		return old, nil
	}
	newGroup, newArchive := group, archive
	if next.GroupID != nil {
		old.GroupID = &group
		newGroup = *next.GroupID
	}
	if next.ArchivedAt != nil {
		old.ArchivedAt = &archive
		newArchive = *next.ArchivedAt
	}
	if newGroup < 0 || newArchive < 0 {
		return old, ErrSort
	}
	if next.ItemID > 0 {
		_, err = tx.ExecContext(ctx, `INSERT INTO shelf VALUES(?,?,?) ON CONFLICT(item_id) DO UPDATE SET group_id=excluded.group_id,archived_at=excluded.archived_at`, next.ItemID, nullID(newGroup), nullID(newArchive))
		if archive != 0 && newArchive == 0 && subscription != 0 {
			returned.note(subscription, next.ItemID)
		}
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO show_shelf VALUES(?,?,?,?) ON CONFLICT(library_id,series_key) DO UPDATE SET group_id=excluded.group_id,archived_at=excluded.archived_at`, next.LibraryID, next.Key, nullID(newGroup), nullID(newArchive))
		if err == nil && archive != 0 && newArchive == 0 {
			rows, e := tx.QueryContext(ctx, "SELECT show_id,id FROM item WHERE library_id=? AND series_key=? AND state='have' AND show_id IS NOT NULL", next.LibraryID, next.Key)
			_, err = collect(rows, e, func(row scanner) (id int64, err error) {
				var item int64
				err = row.Scan(&id, &item)
				if err == nil {
					returned.note(id, item)
				}
				return
			})
		}
	}
	if errors.Is(translate(err), ErrInUse) {
		return old, ErrNotFound
	}
	return old, err
}

// returns lists the videos brought back, by subscription.
type returns map[int64]map[int64]bool

func (r returns) note(show, item int64) {
	if r[show] == nil {
		r[show] = map[int64]bool{}
	}
	r[show][item] = true
}

// Protect the videos coming back and any that they displace. Don't
// claim unrelated videos that were already beyond the limit.
func protectReturned(ctx context.Context, tx *sql.Tx, shows returns, now time.Time) error {
	for id, returned := range shows {
		show, err := scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id=?", id))
		if err != nil {
			return err
		}
		if show.Keep.IsZero() {
			continue
		}
		videos, err := listHeld(ctx, tx, show, now, nil, returningVideos)
		if err != nil {
			return err
		}
		after, _ := beyond(videos, show.Keep.Last)
		for i, v := range videos {
			if returned[v.ItemID] {
				videos[i].outsideLimit = true
				videos[i].mayGo = false
			}
		}
		before, _ := beyond(videos, show.Keep.Last)
		for i, v := range videos {
			if after[i] && !before[i] {
				if err := execOne(ctx, tx, "UPDATE item SET asked=1 WHERE id=?", v.ItemID); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// A move can stop between episodes. Keep both places until the last
// episode leaves. At a merge, preserve either archive and the destination group.
func moveShelf(ctx context.Context, tx *sql.Tx, key string, from, to int64) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO show_shelf SELECT ?,series_key,group_id,archived_at FROM show_shelf WHERE library_id=? AND series_key=?
 ON CONFLICT(library_id,series_key) DO UPDATE SET group_id=COALESCE(group_id,excluded.group_id),archived_at=COALESCE(archived_at,excluded.archived_at)`, to, from, key)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM show_shelf WHERE library_id=?1 AND series_key=?2 AND NOT EXISTS
 (SELECT 1 FROM item WHERE library_id=?1 AND series_key=?2 AND state='have')`, from, key)
	return err
}

// SortChannels reads only the singles on the requested page, after the
// covering index has done the browsing. Two channels can share a name.
func (s *Store) SortChannels(ctx context.Context, cards []Card) (map[int64]string, error) {
	var ids []int64
	for _, c := range cards {
		if c.SeriesKey == "" {
			ids = append(ids, c.ItemID)
		}
	}
	keys := map[int64]string{}
	if len(ids) == 0 {
		return keys, nil
	}
	wanted, err := toJSON(ids)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,extractor,json_extract(media_json,'$.ChannelID') FROM item WHERE id IN (SELECT value FROM json_each(?))`, wanted)
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var extractor string
		var channel sql.NullString
		err = row.Scan(&id, &extractor, &channel)
		if channel.String != "" {
			keys[id] = extractor + ":" + channel.String
		}
		return
	})
	return keys, err
}
