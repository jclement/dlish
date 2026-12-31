// Deleting videos, for a person or because a subscription keeps only its newest.
//
// A video is marked as deleted first and its files go afterwards, so its file records are what is left
// to do. A crash in between loses nothing: see BuriedItems. This file changes no disk.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Keep limits what a subscription holds on to. Zero means no limit.
type Keep struct {
	Last int // its newest videos. See isNewer
	Days int // since a video arrived
	// Unwatched lets the limits delete videos that nobody has watched here. Without it those stay.
	Unwatched bool
}

// justWatched is how long after someone last watched or marked a video no limit deletes it. It counts as
// watched before its end, and may be playing still.
const justWatched = 24 * time.Hour

// IsZero reports whether everything is kept.
func (k Keep) IsZero() bool { return k.Last <= 0 && k.Days <= 0 }

// Spare is a video that a limit would delete.
type Spare struct {
	ItemID      int64
	Title       string
	PublishedAt time.Time // zero if unknown
	Bytes       int64
}

// held is a video that a show has, with what decides whether it goes.
type held struct {
	Spare
	published sql.NullInt64
	place     sql.NullInt64 // see placeEntries
	// mayGo is set if nothing but the limits keeps it, and isOld if it has been here for too long.
	mayGo, isOld bool
	outsideLimit bool // still evidence of whether the listing agrees with the dates
}

type limitUse int

const (
	deletingVideos limitUse = iota
	downloadingVideo
	returningVideos
)

// listHeld reads the videos of a show. One may go if nothing else wants it: it came from this
// subscription, nobody asked for it, no other show does, and dlish itself wrote its files and noted when.
// Subtitles that are only waited for do not keep it, but it stays while they are being fetched or filed.
// One that nobody has watched stays too, unless the limits say otherwise. Those on a disk that is away
// wait until it is back.
//
// A video requested by a person and found on disk (including an import)
// takes no place in a subscription’s limit, even if the site lists it later.
// An arrival from before the subscription, or before the video itself, was noted by a wrong clock.
func listHeld(ctx context.Context, q querier, show Show, now time.Time, away []int64, use limitUse) ([]held, error) {
	// When bringing things back, judge them as if they had been watched
	// and the grace period and any work on them were over. Keep the real clock for age limits.
	args := []any{show.Keep.Unwatched || use == returningVideos, use == returningVideos, now.Add(-justWatched).UnixMilli(),
		use == returningVideos, use == returningVideos}
	for _, id := range away {
		args = append(args, id)
	}
	args = append(args, show.Keep.Days, now.AddDate(0, 0, -show.Keep.Days).UnixMilli(), use != downloadingVideo, show.ID, show.ID)
	rows, err := q.QueryContext(ctx, `SELECT item.id, item.title, (SELECT COALESCE(SUM(size), 0) FROM file WHERE item_id = item.id AND kind <> 'old'), item.published_at,
			(SELECT MAX(place) FROM show_entry WHERE show_id = show.id AND item_id = item.id) AS place,
			item.show_id IS show.id AND item.asked = 0 AND item.created_at >= show.subscribed_at
				AND (? OR EXISTS (SELECT 1 FROM watch WHERE item_id = item.id AND watched_at IS NOT NULL))
				AND (? OR NOT EXISTS (SELECT 1 FROM watch WHERE item_id = item.id AND updated_at > ?))
				AND NOT EXISTS (SELECT 1 FROM show_entry WHERE item_id = item.id AND show_id <> show.id AND wanted = 1)
				AND (? OR NOT EXISTS (SELECT 1 FROM refile WHERE item_id=item.id AND started=1 AND outcome=''))
				AND (? OR NOT EXISTS (SELECT 1 FROM job WHERE item_id = item.id AND state IN ('queued', 'running', 'waiting', 'needs_user')
					AND (kind = 'download' OR state = 'running' OR EXISTS (SELECT 1 FROM filing_journal WHERE job_id = job.id))))
				AND NOT EXISTS (SELECT 1 FROM file WHERE item_id = item.id AND kind <> 'old'
					AND (found IN (1, 2) AND kind = 'media' OR modified_at IS NULL OR library_id IN (`+placeholders(len(away))+`))),
			COALESCE(? > 0 AND item.arrived_at < ?
				AND item.arrived_at >= MAX(show.subscribed_at, item.created_at, COALESCE(item.published_at, 0)), 0),
			item.asked = 1 AND EXISTS (SELECT 1 FROM file WHERE item_id = item.id AND kind = 'media' AND found = 1)
				OR (? AND (EXISTS (SELECT 1 FROM shelf WHERE item_id=item.id AND archived_at IS NOT NULL)
				OR EXISTS (SELECT 1 FROM show_shelf WHERE library_id=item.library_id AND series_key=item.series_key AND archived_at IS NOT NULL)))
		FROM show JOIN item ON item.id IN (SELECT item_id FROM show_entry WHERE show_id = ? AND wanted = 1)
		WHERE show.id = ? AND item.state = 'have'
		ORDER BY item.published_at DESC, place DESC, item.id`, args...)
	return collect(rows, err, func(row scanner) (one held, err error) {
		err = row.Scan(&one.ItemID, &one.Title, &one.Bytes, &one.published, &one.place, &one.mayGo, &one.isOld, &one.outsideLimit)
		// Keep archived dates as evidence when the listing contradicts itself.
		one.mayGo = one.mayGo && !one.outsideLimit
		one.PublishedAt = fromMillis(one.published)
		return one, err
	})
}

const day = 24 * 60 * 60 * 1000 // in milliseconds

// isNewer reports whether a video is certainly newer than another. Dates decide, and where they are equal
// or missing the listing's order does, unless that contradicts the dates anywhere: see isInOrder. A date
// without a time of day says nothing about other videos of that day.
//
// It never runs in a circle, so of any number of videos at least one has none newer.
func isNewer(a, b held, isOrdered bool) bool {
	isPlaced := a.place.Valid && b.place.Valid && a.place.Int64 > b.place.Int64
	one, other := a.published.Int64, b.published.Int64
	if !a.published.Valid || !b.published.Valid || one == other {
		return isOrdered && isPlaced
	}
	isWholeDay := one%day == 0 || other%day == 0
	return one > other && (!isWholeDay || one/day != other/day)
}

// isInOrder reports whether the order of the listing agrees with the dates there are.
func isInOrder(videos []held) bool {
	placed := slices.DeleteFunc(slices.Clone(videos), func(one held) bool { return !one.place.Valid || !one.published.Valid })
	slices.SortFunc(placed, func(a, b held) int { return cmp.Compare(b.place.Int64, a.place.Int64) })
	return slices.IsSortedFunc(placed, func(a, b held) int { return cmp.Compare(b.published.Int64, a.published.Int64) })
}

// beyond says which videos the limits leave over, and how many stay because nobody can tell whether they are
// among the newest. A video is over the number if that many are certainly newer, and if every video that the
// limit keeps is certainly newer too: a limit never deletes a video while it keeps an older one. Those that
// something else keeps do not count for that.
func beyond(videos []held, last int) (goes []bool, unclear int) {
	isOrdered := isInOrder(videos)
	counted := slices.DeleteFunc(slices.Clone(videos), func(v held) bool { return v.outsideLimit })
	goes = make([]bool, len(videos))
	var kept []int
	for i, one := range videos {
		goes[i] = one.mayGo && (one.isOld || last > 0 && countNewer(counted, one, isOrdered) >= last)
		if one.mayGo && !goes[i] {
			kept = append(kept, i)
		}
	}
	for len(kept) > 0 { // what stays may in turn keep others
		stays := videos[kept[0]]
		kept = kept[1:]
		for i, one := range videos {
			if goes[i] && !one.isOld && !isNewer(stays, one, isOrdered) {
				goes[i] = false
				kept = append(kept, i)
			}
		}
	}
	for i, one := range videos {
		if last > 0 && one.mayGo && !goes[i] && countOlder(counted, one, isOrdered) < len(counted)-last {
			unclear++
		}
	}
	return goes, unclear
}

// countNewer counts the videos that are certainly newer than one.
func countNewer(videos []held, one held, isOrdered bool) (count int) {
	for _, other := range videos {
		if isNewer(other, one, isOrdered) {
			count++
		}
	}
	return count
}

func countOlder(videos []held, one held, isOrdered bool) (count int) {
	for _, other := range videos {
		if isNewer(one, other, isOrdered) {
			count++
		}
	}
	return count
}

// findSpare is the one place that decides what a limit deletes, for counting and for deleting. The newest
// comes first. unclear is as in beyond.
func findSpare(ctx context.Context, q querier, show Show, now time.Time, away []int64) (spare []Spare, unclear int, err error) {
	if show.Keep.IsZero() {
		return nil, 0, nil
	}
	videos, err := listHeld(ctx, q, show, now, away, deletingVideos)
	if err != nil {
		return nil, 0, err
	}
	goes, unclear := beyond(videos, show.Keep.Last)
	for i, one := range videos {
		if goes[i] {
			spare = append(spare, one.Spare)
		}
	}
	return spare, unclear, nil
}

// ListSpare returns what the limits of show, as it is given, would delete now, the newest first. It leaves
// out videos in the libraries away. unclear is how many others stay only because neither dates nor the
// listing tell whether they are among the newest.
func (s *Store) ListSpare(ctx context.Context, show Show, away []int64) (spare []Spare, unclear int, err error) {
	spare, unclear, err = findSpare(ctx, s.db, show, s.now(), away)
	if err != nil {
		return nil, 0, fmt.Errorf("looking for what subscription %d would delete: %w", show.ID, err)
	}
	return spare, unclear, nil
}

// Expire marks as deleted those of the given videos that a subscription still does not keep, and returns
// them. One that is paused or has ended deletes nothing. Without useDays only the number of videos counts.
func (s *Store) Expire(ctx context.Context, showID int64, among []int64, useDays bool) (ids []int64, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		show, err := scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id = ?", showID))
		if err != nil || !show.Subscribed || show.Paused {
			return err
		}
		if !useDays {
			show.Keep.Days = 0
		}
		spare, _, err := findSpare(ctx, tx, show, s.now(), nil)
		if err != nil {
			return err
		}
		for _, one := range spare {
			if !slices.Contains(among, one.ItemID) {
				continue
			}
			if err := s.bury(ctx, tx, one.ItemID); err != nil {
				return err
			}
			ids = append(ids, one.ItemID)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("expiring videos of subscription %d: %w", showID, err)
	}
	return ids, nil
}

// HasRoom counts archived videos just as before archiving. Hiding one
// must never open a place for an older download.
func (s *Store) HasRoom(ctx context.Context, show Show, item Item) (bool, error) {
	if show.Keep.Last <= 0 || !show.Keep.Unwatched || show.Paused || item.ShowID != show.ID {
		return true, nil
	}
	one := held{mayGo: true, published: sql.NullInt64{Int64: item.Media.PublishedAt.UnixMilli(), Valid: !item.Media.PublishedAt.IsZero()}}
	var isEarlier bool
	err := s.db.QueryRowContext(ctx, `SELECT item.created_at < show.subscribed_at,
		(SELECT MAX(place) FROM show_entry WHERE show_id = show.id AND item_id = item.id)
		FROM show JOIN item ON item.id = ? WHERE show.id = ?`, item.ID, show.ID).Scan(&isEarlier, &one.place)
	if err != nil {
		return false, fmt.Errorf("finding the place of item %d: %w", item.ID, err)
	}
	videos, err := listHeld(ctx, s.db, show, s.now(), nil, downloadingVideo)
	if err != nil {
		return false, fmt.Errorf("counting newer videos of show %d: %w", show.ID, err)
	}
	videos = append(slices.DeleteFunc(videos, func(other held) bool { return other.ItemID == item.ID }), one)
	for i := range videos {
		videos[i].isOld = false // only the number counts here
	}
	goes, _ := beyond(videos, show.Keep.Last)
	return isEarlier || !goes[len(goes)-1], nil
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
	var pending bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM refile WHERE item_id=? AND started=1 AND outcome='')", id).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrJobOpen
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM shelf WHERE item_id=?", id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM watch WHERE item_id = ?", id); err != nil {
		return err
	}
	if err := execOne(ctx, tx, "UPDATE item SET state = 'deleted', updated_at = ? WHERE id = ? AND state <> 'deleted'",
		s.now().UnixMilli(), id); err != nil {
		return err
	}
	// Folder reservations survive deletion. A later show at that place
	// must not inherit the old show's archive or group.
	_, err := tx.ExecContext(ctx, `DELETE FROM show_shelf
		WHERE (library_id,series_key)=(SELECT library_id,series_key FROM item WHERE id=?)
		AND NOT EXISTS (SELECT 1 FROM item i WHERE i.library_id=show_shelf.library_id
			AND i.series_key=show_shelf.series_key AND `+hasCopy+`)`, id)
	return err
}

// BuriedItems returns the videos with files on record that are to be deleted: deleted ones, and those that still have
// some of a copy that was deleted before.
func (s *Store) BuriedItems(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT DISTINCT item.id FROM item JOIN file ON file.item_id = item.id WHERE state = 'deleted' OR kind = 'old'")
	ids, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for files to delete: %w", err)
	}
	return ids, nil
}

// toRemove is SQL that holds for a file that is to be deleted.
const toRemove = "(kind = 'old' OR " + isBuried + ")"

// FilesToRemove returns those files of an item that are to be deleted: all of a deleted video, and otherwise those of
// a copy that was deleted before the present one was filed.
func (s *Store) FilesToRemove(ctx context.Context, itemID int64) ([]File, error) {
	files, err := filesWhere(ctx, s.db, itemID, toRemove)
	if err != nil {
		return nil, fmt.Errorf("looking for files of item %d to delete: %w", itemID, err)
	}
	return files, nil
}

// MayBeSame returns the files that stay and could be the very same one on disk as an old file: those of its own video,
// and any others of its size. An old file goes only if its size is as recorded, so one of another size cannot be it.
// Names do not tell, and nor does the library: a disk can take two names for equal, and the folder of one library can lie
// in that of another or be a link to it.
func (s *Store) MayBeSame(ctx context.Context, itemID int64, old File) ([]File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id, rel_path FROM file
		WHERE NOT (library_id = ? AND rel_path = ?) AND (item_id = ? OR size = ?) AND NOT `+toRemove,
		old.LibraryID, old.Path, itemID, old.Size)
	files, err := collect(rows, err, func(row scanner) (file File, err error) {
		err = row.Scan(&file.LibraryID, &file.Path)
		return file, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for other names of %s: %w", old.Path, err)
	}
	return files, nil
}

// ForgetFiles drops the records of these files of an item, once they are gone or given up. It leaves any others, as
// someone may have deleted the video meanwhile, and then the rest of its files are still there.
func (s *Store) ForgetFiles(ctx context.Context, itemID int64, files []File) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, file := range files {
			if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id = ? AND library_id = ? AND rel_path = ?",
				itemID, file.LibraryID, file.Path); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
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
