// Deleting whole shows and many videos at once, as a person asked for it.
//
// findDoom decides what a request covers, for the question before it and for the deletion itself, so the two
// cannot differ. BeginDeletion only notes what is to go. The queue then deletes one video after another with
// DeleteAgreed, however long that takes. This file changes no disk.
//
// The newer wish wins: whoever asks for a video again meanwhile takes it off the list of what is to be deleted,
// in the same transaction. See takeOff.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jclement/dlish/internal/model"
)

// Scope is what someone wants to delete: videos they picked, and whole shows, named by their entry or by where
// they are on disk.
type Scope struct {
	Items  []int64
	Shows  []int64
	Places []ShowPlace
}

// Doom is everything a Scope covers now.
type Doom struct {
	Videos []Candidate // by title of their show and in its order
	// Shows are those that go as a whole. Their subscriptions end.
	Shows []Show
	// Places are where whole shows have files.
	Places []ShowPlace
}

// Candidate is a video that a Scope covers: it has files, or waits in the queue.
type Candidate struct {
	Spare
	// Key is the site's name for the video. An ID can come to mean another one: see dropItem.
	Key       string
	LibraryID int64
	State     model.ItemState
	// IsRecorded is set if there are files on record. Those of a video that waits to be fetched again are from before.
	IsRecorded bool
	// IsQueued is set if it has an unfinished download, and IsFiling if that has begun to put files into the
	// library, or stopped half way.
	IsQueued, IsFiling bool
	// WantedBy names other shows that want it as well.
	WantedBy []string
	// IsAsked is set if it is in a show that goes as a whole, but a person had asked for this very video.
	IsAsked  bool
	Archived bool // includes an episode of an archived show
}

// NeedsChoice reports whether the video goes only if a person says so for it.
func (c Candidate) NeedsChoice() bool { return len(c.WantedBy) > 0 || c.IsAsked || c.Archived }

// FindDoom says what a scope covers now.
func (s *Store) FindDoom(ctx context.Context, scope Scope) (Doom, error) {
	doom, err := findDoom(ctx, s.db, scope)
	if err != nil {
		return doom, fmt.Errorf("looking for what to delete: %w", err)
	}
	return doom, nil
}

func findDoom(ctx context.Context, q querier, scope Scope) (doom Doom, err error) {
	if doom.Shows, err = showsIn(ctx, q, scope); err != nil {
		return doom, err
	}
	ids := make([]int64, len(doom.Shows))
	for i, show := range doom.Shows {
		ids[i] = show.ID
	}
	if doom.Places, err = placesOf(ctx, q, ids, scope.Places); err != nil {
		return doom, err
	}
	doom.Videos, err = candidates(ctx, q, scope.Items, ids, doom.Places)
	return doom, err
}

// showsIn returns the shows a scope names, and those that file videos where it names a place. A pasted video
// joined its channel, as in ShowPlaces.
func showsIn(ctx context.Context, q querier, scope Scope) ([]Show, error) {
	ids, err := toJSON(orNone(scope.Shows))
	if err != nil {
		return nil, err
	}
	places, err := placesJSON(scope.Places)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `WITH place AS (`+placeRows+`)
		SELECT `+showColumns+` FROM show WHERE id IN (SELECT value FROM json_each(?2)) OR id IN (
			SELECT i.show_id FROM item i JOIN place ON i.library_id = place.library_id AND i.series_key = place.series_key
				WHERE i.state IN ('have', 'missing')
			UNION
			SELECT e.show_id FROM item i JOIN place ON i.library_id = place.library_id AND i.series_key = place.series_key
				JOIN show_entry e ON e.item_id = i.id AND e.wanted = 1 JOIN show s ON s.id = e.show_id AND s.source = 'channel'
				WHERE i.state IN ('have', 'missing') AND i.show_id IS NULL)
		ORDER BY title COLLATE NOCASE, id`, places, ids)
	return collect(rows, err, scanShow)
}

// placeRows makes a table of the places in parameter 1.
const placeRows = `SELECT json_extract(value, '$[0]') AS library_id, json_extract(value, '$[1]') AS series_key FROM json_each(?1)`

func placesJSON(places []ShowPlace) (string, error) {
	pairs := make([][2]any, len(places))
	for i, place := range places {
		pairs[i] = [2]any{place.LibraryID, place.SeriesKey}
	}
	return toJSON(pairs)
}

func orNone(ids []int64) []int64 { return append([]int64{}, ids...) }

// placesOf returns where shows have filed videos, and the places that were named, each once.
func placesOf(ctx context.Context, q querier, shows []int64, named []ShowPlace) ([]ShowPlace, error) {
	ids, err := toJSON(orNone(shows))
	if err != nil {
		return nil, err
	}
	places, err := placesJSON(named)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `WITH place AS (`+placeRows+`)
		SELECT f.library_id, f.series_key FROM show_folder f WHERE EXISTS (
				SELECT 1 FROM place WHERE place.library_id = f.library_id AND place.series_key = f.series_key)
			OR (f.library_id, f.series_key) IN (SELECT library_id, series_key FROM item
				WHERE show_id IN (SELECT value FROM json_each(?2)) AND state IN ('have', 'missing') AND library_id IS NOT NULL AND series_key IS NOT NULL)
		ORDER BY f.folder_key, f.library_id`, places, ids)
	return collect(rows, err, func(row scanner) (place ShowPlace, err error) {
		err = row.Scan(&place.LibraryID, &place.SeriesKey)
		return place, err
	})
}

// openJobs are the states of an unfinished job.
const openJobs = "('queued', 'running', 'waiting', 'needs_user')"

// A cancelled download can leave files on record whether the video was deleted or only missing.
// The mark from noteDeletedCopy concerns replacement, not what a person can ask to delete.
const hasCopy = `(i.state IN ('have', 'missing') OR (i.state = 'wanted' AND EXISTS
	(SELECT 1 FROM file WHERE item_id = i.id AND kind <> 'old')))`

// CanDeleteItem reports whether a single video can be considered for deletion outside the queue.
func (s *Store) CanDeleteItem(ctx context.Context, id int64) (ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT `+hasCopy+` AND (i.state <> 'wanted' OR NOT EXISTS
		(SELECT 1 FROM job WHERE item_id = i.id AND kind = 'download' AND state IN `+openJobs+`))
		FROM item i WHERE i.id = ?`, id).Scan(&ok)
	return ok, translate(err)
}

// candidates reads the videos picked by hand and those of whole shows: what is filed with the show, what the
// show filed, and what it wants.
func candidates(ctx context.Context, q querier, items, shows []int64, places []ShowPlace) ([]Candidate, error) {
	encoded := make([]any, 0, 3)
	inPlaces, err := placesJSON(places)
	if err != nil {
		return nil, err
	}
	encoded = append(encoded, inPlaces)
	for _, ids := range [][]int64{items, shows} {
		list, err := toJSON(orNone(ids))
		if err != nil {
			return nil, err
		}
		encoded = append(encoded, list)
	}
	rows, err := q.QueryContext(ctx, `WITH place AS (`+placeRows+`),
		picked AS (SELECT value AS id FROM json_each(?2)),
		whole AS (SELECT value AS id FROM json_each(?3)),
		covered AS (
			SELECT id FROM picked
			UNION SELECT i.id FROM item i JOIN place ON i.library_id = place.library_id AND i.series_key = place.series_key
			UNION SELECT id FROM item WHERE show_id IN (SELECT id FROM whole)
			UNION SELECT item_id FROM show_entry WHERE show_id IN (SELECT id FROM whole) AND wanted = 1 AND item_id IS NOT NULL)
		SELECT i.id, i.title, (SELECT COALESCE(SUM(size), 0) FROM file WHERE item_id = i.id AND kind <> 'old'), i.published_at,
			i.extractor || ' ' || i.video_id, COALESCE(i.library_id, 0), i.state, EXISTS (SELECT 1 FROM file WHERE item_id = i.id AND kind <> 'old'),
			job.id IS NOT NULL, EXISTS (SELECT 1 FROM filing_journal WHERE job_id = job.id),
			-- Whoever picks a video knows the show it is filed with. A whole show has no say in its own videos.
			(SELECT json_group_array(DISTINCT s.title) FROM show_entry e JOIN show s ON s.id = e.show_id
				WHERE e.item_id = i.id AND e.wanted = 1 AND s.id NOT IN (SELECT id FROM whole)
					AND (i.id NOT IN (SELECT id FROM picked) OR s.id IS NOT i.show_id AND (i.show_id IS NOT NULL OR s.source <> 'channel'))),
			-- A show of nothing but pasted videos has no others to tell them from. All of a list downloaded once was asked for.
			i.asked = 1 AND i.id NOT IN (SELECT id FROM picked) AND EXISTS (SELECT 1 FROM whole)
				AND (i.show_id IS NULL OR EXISTS (SELECT 1 FROM show s WHERE s.id = i.show_id AND s.subscribed = 1)),
			EXISTS(SELECT 1 FROM shelf WHERE item_id=i.id AND archived_at IS NOT NULL)
				OR EXISTS(SELECT 1 FROM show_shelf WHERE library_id=i.library_id AND series_key=i.series_key AND archived_at IS NOT NULL)
		FROM covered JOIN item i ON i.id = covered.id
		LEFT JOIN job ON job.item_id = i.id AND job.kind = '`+JobDownload+`' AND job.state IN `+openJobs+`
		WHERE `+hasCopy+` OR job.id IS NOT NULL
		ORDER BY i.channel COLLATE NOCASE, i.series_key, i.season, i.episode, i.published_at, i.id`, encoded...)
	return collect(rows, err, scanCandidate)
}

func scanCandidate(row scanner) (one Candidate, err error) {
	var published sql.NullInt64
	var wantedBy string
	if err := row.Scan(&one.ItemID, &one.Title, &one.Bytes, &published, &one.Key, &one.LibraryID, &one.State, &one.IsRecorded,
		&one.IsQueued, &one.IsFiling, &wantedBy, &one.IsAsked, &one.Archived); err != nil {
		return one, err
	}
	one.PublishedAt = fromMillis(published)
	return one, json.Unmarshal([]byte(wantedBy), &one.WantedBy)
}

// ---- Beginning ----

// Chosen are the videos that go, by ID, and whether the person was told that files of them go too.
type Chosen map[int64]bool

// BeginDeletion notes what is to be deleted: check gets what the scope covers and returns the videos that go, or
// an error, and then nothing changes. All else happens at once: the subscriptions of whole shows end, videos
// that wait or are being downloaded leave the queue and count as deleted, searches for subtitles end, and videos
// with files wait for DeleteAgreed. It returns the jobs it ended, whose workers do not know yet.
//
// It returns ErrFiling if a chosen video is just being filed.
func (s *Store) BeginDeletion(ctx context.Context, scope Scope, check func(Doom) (Chosen, error)) (ended []Job, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		doom, err := findDoom(ctx, tx, scope)
		if err != nil {
			return err
		}
		chosen, err := check(doom)
		if err != nil {
			return err
		}
		if err := forgetReported(ctx, tx); err != nil {
			return err
		}
		for _, video := range doom.Videos {
			withFiles, goes := chosen[video.ItemID]
			if !goes {
				continue
			}
			if job, err := s.doom(ctx, tx, video, withFiles); err != nil {
				return fmt.Errorf("item %d: %w", video.ItemID, err)
			} else if job != nil {
				ended = append(ended, *job)
			}
		}
		if err := endShows(ctx, tx, doom); err != nil {
			return err
		}
		return clearReport(ctx, tx)
	})
	if err != nil {
		return nil, fmt.Errorf("beginning to delete: %w", err)
	}
	return ended, nil
}

// doom takes one video out of the queue, and has its files wait for deletion if the person was told of them. If
// not, those that turn up later stay: their records go.
func (s *Store) doom(ctx context.Context, tx *sql.Tx, video Candidate, withFiles bool) (ended *Job, err error) {
	if video.IsFiling {
		return nil, ErrFiling
	}
	if video.IsQueued {
		job, err := openJob(ctx, tx, video.ItemID)
		if err != nil {
			return nil, err
		}
		if err := s.cancelJob(ctx, tx, job.ID); err != nil {
			return nil, err
		}
		if !withFiles || !video.IsRecorded {
			// It is done with, and noted all the same: a report counts every video that the person agreed to.
			if _, err := tx.ExecContext(ctx, `INSERT INTO deletion_item (item_id, outcome, with_files) VALUES (?, 'gone', 0)
				ON CONFLICT (item_id) DO UPDATE SET outcome = 'gone', with_files = 0, arrived_at = NULL`, video.ItemID); err != nil {
				return nil, err
			}
			return &job, s.buryEntry(ctx, tx, video.ItemID)
		}
		ended = &job
	} else if ended, err = s.endSearch(ctx, tx, video.ItemID); err != nil {
		return nil, err
	}
	if video.IsQueued || video.State == model.ItemWanted {
		// Whether the download ended here or earlier, only the previous copy remains.
		if _, err := tx.ExecContext(ctx, "UPDATE item SET state = 'missing', updated_at = ? WHERE id = ?", s.now().UnixMilli(), video.ItemID); err != nil {
			return nil, err
		}
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO deletion_item (item_id, with_files, arrived_at) SELECT id, ?, arrived_at FROM item WHERE id = ?
		ON CONFLICT (item_id) DO UPDATE SET outcome = '', with_files = excluded.with_files, arrived_at = excluded.arrived_at`, withFiles, video.ItemID)
	return ended, err
}

// buryEntry deletes a video of which no file goes, except those of an earlier copy: that was deleted before.
func (s *Store) buryEntry(ctx context.Context, tx *sql.Tx, id int64) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id = ? AND kind <> 'old'", id); err != nil {
		return err
	}
	return s.bury(ctx, tx, id)
}

// endShows ends the subscriptions of whole shows. They want nothing any more, so they keep no video that
// another one lists. What stays in the queue for another show is then filed with that one.
func endShows(ctx context.Context, tx *sql.Tx, doom Doom) error {
	for _, show := range doom.Shows {
		for _, change := range []string{
			"INSERT INTO deletion_end (show_id) SELECT id FROM show WHERE id = ? AND subscribed = 1 ON CONFLICT DO NOTHING",
			"UPDATE show SET subscribed = 0, paused = 0, next_check_at = NULL, problem = '' WHERE id = ?",
			"UPDATE show_entry SET wanted = 0, look_at = NULL WHERE show_id = ?",
			`UPDATE item SET show_id = COALESCE((SELECT MIN(show_id) FROM show_entry WHERE item_id = item.id AND wanted = 1), show_id)
				WHERE show_id = ? AND state = 'wanted' AND series_key IS NULL`,
		} {
			if _, err := tx.ExecContext(ctx, change, show.ID); err != nil {
				return err
			}
		}
	}
	for _, place := range doom.Places {
		if _, err := tx.ExecContext(ctx, "INSERT INTO deletion_show (library_id, series_key) VALUES (?, ?) ON CONFLICT DO NOTHING",
			place.LibraryID, place.SeriesKey); err != nil {
			return err
		}
	}
	return nil
}

// ---- Going on ----

// Outcome is what became of a video that was to be deleted.
type Outcome string

// The outcomes.
const (
	OutcomeGone    Outcome = "gone"
	OutcomeKept    Outcome = "kept"    // its own file is not there as dlish left it, so all of it stays
	OutcomeUnseen  Outcome = "unseen"  // dlish cannot look at its files, so all of it stays
	OutcomeListed  Outcome = "listed"  // a subscription came to want it by itself before its turn
	OutcomeStopped Outcome = "stopped" // someone stopped the deleting before its turn
	OutcomeStuck   Outcome = "stuck"   // it counts as deleted, but some files could not be deleted yet
)

// Deletion is how far the deleting is. Waiting are still to go, and the others in Total that no number here
// counts are gone.
type Deletion struct {
	Total, Waiting, Kept, Unseen, Listed, Stopped, Stuck int
}

// GetDeletion returns how far the deleting is. All is zero if there is none, and none to report on.
func (s *Store) GetDeletion(ctx context.Context) (deletion Deletion, err error) {
	rows, err := s.db.QueryContext(ctx, "SELECT outcome, COUNT(*) FROM deletion_item GROUP BY outcome")
	_, err = collect(rows, err, func(row scanner) (outcome Outcome, err error) {
		var count int
		err = row.Scan(&outcome, &count)
		deletion.Total += count
		switch outcome {
		case "":
			deletion.Waiting = count
		case OutcomeKept:
			deletion.Kept = count
		case OutcomeUnseen:
			deletion.Unseen = count
		case OutcomeListed:
			deletion.Listed = count
		case OutcomeStopped:
			deletion.Stopped = count
		case OutcomeStuck:
			deletion.Stuck = count
		case OutcomeGone:
		}
		return outcome, err
	})
	if err != nil {
		return deletion, fmt.Errorf("reading how far deleting is: %w", err)
	}
	return deletion, nil
}

// EndedShows returns the titles of the subscriptions that ended with the deleting and did not come back.
func (s *Store) EndedShows(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(NULLIF(title, ''), url) FROM show JOIN deletion_end ON show_id = id
		WHERE subscribed = 0 ORDER BY title COLLATE NOCASE, id`)
	titles, err := collect(rows, err, func(row scanner) (title string, err error) {
		err = row.Scan(&title)
		return title, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for ended subscriptions: %w", err)
	}
	return titles, nil
}

// Waiting is a video that is still to be deleted.
type Waiting struct {
	ItemID int64
	// WithFiles is set if the person was told that files of it go. If not, and there are some after all, it stays.
	WithFiles bool
}

// WaitingDeletions returns the videos that are still to be deleted, in the order they came to be known.
func (s *Store) WaitingDeletions(ctx context.Context) ([]Waiting, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT item_id, with_files FROM deletion_item WHERE outcome = '' ORDER BY item_id")
	waiting, err := collect(rows, err, func(row scanner) (one Waiting, err error) {
		err = row.Scan(&one.ItemID, &one.WithFiles)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for videos to delete: %w", err)
	}
	return waiting, nil
}

// IsDoomed reports whether a video is still to be deleted.
func (s *Store) IsDoomed(ctx context.Context, itemID int64) (bool, error) {
	found, err := isDoomed(ctx, s.db, itemID)
	if err != nil {
		return false, fmt.Errorf("looking whether item %d is to be deleted: %w", itemID, err)
	}
	return found, nil
}

func isDoomed(ctx context.Context, q querier, itemID int64) (found bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM deletion_item WHERE item_id = ? AND outcome = '')", itemID).Scan(&found)
	return found, err
}

// DeleteAgreed turns a video into a tombstone if it is still to be deleted, and reports whether it is one now. It
// asks here and not before, because someone may ask for the video or stop the deleting at any moment. It returns
// ErrJobOpen, and changes nothing, while something else is being done with the video.
func (s *Store) DeleteAgreed(ctx context.Context, itemID int64) (isDeleted bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var withFiles, isNewer bool
		var state model.ItemState
		err := tx.QueryRowContext(ctx, `SELECT with_files, state = 'have' AND item.arrived_at IS NOT deletion_item.arrived_at, state
			FROM deletion_item JOIN item ON id = item_id WHERE item_id = ? AND outcome = ''`, itemID).Scan(&withFiles, &isNewer, &state)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if state == model.ItemDeleted { // by another way, or before dlish stopped
			isDeleted = true
			return nil
		}
		if isNewer || state != model.ItemHave && state != model.ItemMissing {
			_, err := takeOff(ctx, tx, itemID)
			return err
		}
		if _, err := openJob(ctx, tx, itemID); err == nil {
			return ErrJobOpen
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		isDeleted = true
		if !withFiles {
			return s.buryEntry(ctx, tx, itemID)
		}
		return s.bury(ctx, tx, itemID)
	})
	if err != nil {
		return false, fmt.Errorf("deleting item %d: %w", itemID, err)
	}
	return isDeleted, nil
}

// NoteDeletion records what became of a video that waited. Once none waits and none needs explaining, all is
// forgotten.
func (s *Store) NoteDeletion(ctx context.Context, itemID int64, outcome Outcome) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE deletion_item SET outcome = ? WHERE item_id = ? AND outcome = ''", outcome, itemID); err != nil {
			return err
		}
		return clearReport(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("noting that item %d was deleted: %w", itemID, err)
	}
	return nil
}

// ---- Thinking again ----

// takeOff takes a video off the list of what is to be deleted, because someone wants it after all, and reports
// whether it was on it. Everything that makes a video wanted calls it in its own transaction.
func takeOff(ctx context.Context, tx *sql.Tx, itemID int64) (bool, error) {
	result, err := tx.ExecContext(ctx, "DELETE FROM deletion_item WHERE item_id = ? AND outcome IN ('', 'stuck')", itemID)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count == 0 {
		return false, err
	}
	return true, clearReport(ctx, tx)
}

// noteListed is takeOff for a video that dlish has and that a subscription wants by itself. No person said so, so
// whoever agreed to delete it has to learn that it stays.
func noteListed(ctx context.Context, tx *sql.Tx, itemID int64) error {
	_, err := tx.ExecContext(ctx, "UPDATE deletion_item SET outcome = 'listed' WHERE item_id = ? AND outcome = ''", itemID)
	return err
}

// KeepItem keeps a video that dlish has and that was to be deleted, because a person asked for it. It reports
// false, and changes nothing, if that is not so.
func (s *Store) KeepItem(ctx context.Context, itemID int64) (isKept bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		item, err := getItem(ctx, tx, itemID)
		if err != nil || item.State != model.ItemHave {
			return err
		}
		if isKept, err = takeOff(ctx, tx, itemID); err != nil || !isKept {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE item SET asked = 1 WHERE id = ?", itemID)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("keeping item %d: %w", itemID, err)
	}
	return isKept, nil
}

// StopDeletion keeps every video whose turn has not come. What ended with the deleting stays ended.
func (s *Store) StopDeletion(ctx context.Context) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// One that is deleted already is only waiting for its files to go.
		if _, err := tx.ExecContext(ctx, `UPDATE deletion_item SET outcome = 'stopped' WHERE outcome = ''
			AND item_id NOT IN (SELECT id FROM item WHERE state = 'deleted')`); err != nil {
			return err
		}
		return forgetKeptShows(ctx, tx)
	})
	if err != nil {
		return fmt.Errorf("stopping the deleting: %w", err)
	}
	return nil
}

// StoppedMissing returns the videos that StopDeletion kept and that count as missing, though files are on record. One
// that waited to be fetched again does, and its old files may have come back: see MarkFound.
func (s *Store) StoppedMissing(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT item_id FROM deletion_item JOIN item ON id = item_id
		WHERE outcome = 'stopped' AND state = 'missing' AND EXISTS (SELECT 1 FROM file WHERE file.item_id = id AND kind <> 'old') ORDER BY item_id`)
	ids, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for kept videos that count as missing: %w", err)
	}
	return ids, nil
}

// MarkFound records that the files of a missing video are there after all. Look at the disk first. It is not new,
// so its times stay. Its library is that of the files, as someone may have asked for it in another one since. If it was
// deleted once, that no longer holds for these files.
func (s *Store) MarkFound(ctx context.Context, itemID int64) error {
	if err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE file SET found = 0 WHERE item_id = ? AND found = 3 AND kind <> 'old'
				AND EXISTS (SELECT 1 FROM item WHERE id = item_id AND state = 'missing')`, itemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE item SET state = 'have',
				library_id = COALESCE((SELECT library_id FROM file WHERE item_id = item.id AND kind = 'media'), library_id)
			WHERE id = ? AND state = 'missing'`, itemID)
		return err
	}); err != nil {
		return fmt.Errorf("marking item %d as found: %w", itemID, err)
	}
	return nil
}

// ForgetDeletion drops the report on a finished deletion, once someone has read it.
func (s *Store) ForgetDeletion(ctx context.Context) error {
	if err := forgetReported(ctx, s.db); err != nil {
		return fmt.Errorf("forgetting a finished deletion: %w", err)
	}
	return nil
}

func forgetReported(ctx context.Context, q querier) error {
	_, err := q.ExecContext(ctx, "DELETE FROM deletion_item WHERE NOT EXISTS (SELECT 1 FROM deletion_item WHERE outcome = '')")
	return errors.Join(err, clearReport(ctx, q))
}

// clearReport drops a report that has nothing to explain.
func clearReport(ctx context.Context, q querier) error {
	for _, change := range []string{
		"DELETE FROM deletion_item WHERE NOT EXISTS (SELECT 1 FROM deletion_item WHERE outcome <> 'gone')",
		"DELETE FROM deletion_end WHERE NOT EXISTS (SELECT 1 FROM deletion_item)",
	} {
		if _, err := q.ExecContext(ctx, change); err != nil {
			return err
		}
	}
	return nil
}

// ---- A show's own files ----

// EmptyShow is a deleted show without any video left, and its folder.
type EmptyShow struct {
	ShowPlace
	Folder string
}

// EmptyShows returns the deleted shows whose own files can go now. Those that have a video after all are
// forgotten: some stayed, or the show was added again. One with files that wait to be deleted waits as well.
func (s *Store) EmptyShows(ctx context.Context) (empty []EmptyShow, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := forgetKeptShows(ctx, tx); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.library_id, d.series_key, f.folder FROM deletion_show d
			JOIN show_folder f ON f.library_id = d.library_id AND f.series_key = d.series_key WHERE NOT EXISTS (`+itsItems+isThere+`)`)
		empty, err = collect(rows, err, func(row scanner) (one EmptyShow, err error) {
			err = row.Scan(&one.LibraryID, &one.SeriesKey, &one.Folder)
			return one, err
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for shows without videos: %w", err)
	}
	return empty, nil
}

const (
	// itsItems is SQL for the items of a deletion_show d.
	itsItems = "SELECT 1 FROM item i WHERE i.library_id = d.library_id AND i.series_key = d.series_key AND "
	// isThere holds for one that has files. A missing one may be on another disk, so it counts while they are on record.
	isThere = "(i.state = 'have' OR EXISTS (SELECT 1 FROM file WHERE item_id = i.id))"
)

// forgetKeptShows drops the deleted shows of which a video stays or is wanted again. Their own files stay too. A
// search for subtitles is no such wish.
func forgetKeptShows(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM deletion_show AS d WHERE EXISTS (`+itsItems+isThere+` AND i.state <> 'deleted'
			AND NOT EXISTS (SELECT 1 FROM deletion_item WHERE item_id = i.id AND outcome = ''))
		OR EXISTS (`+itsItems+`EXISTS (SELECT 1 FROM job WHERE item_id = i.id AND kind = '`+JobDownload+`' AND state IN `+openJobs+`))`)
	return err
}

// ListShowFiles returns the files of a show itself that dlish wrote.
func (s *Store) ListShowFiles(ctx context.Context, place ShowPlace) ([]File, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT library_id, rel_path, kind, size, modified_at FROM show_file WHERE library_id = ? AND series_key = ? ORDER BY rel_path",
		place.LibraryID, place.SeriesKey)
	files, err := collect(rows, err, func(row scanner) (file File, err error) {
		var modified sql.NullInt64
		err = row.Scan(&file.LibraryID, &file.Path, &file.Kind, &file.Size, &modified)
		file.ModifiedAt = fromMillis(modified)
		return file, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing the files of show %s: %w", place.SeriesKey, err)
	}
	return files, nil
}

// ForgetShow drops the records of a deleted show's own files. Its folder stays reserved: the show gets the same
// one if it comes back.
func (s *Store) ForgetShow(ctx context.Context, place ShowPlace) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, table := range []string{"show_file", "deletion_show"} {
			if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE library_id = ? AND series_key = ?", place.LibraryID, place.SeriesKey); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("forgetting show %s: %w", place.SeriesKey, err)
	}
	return nil
}

// ShowFolder returns the folder of a show in its library.
func (s *Store) ShowFolder(ctx context.Context, place ShowPlace) (folder string, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT folder FROM show_folder WHERE library_id = ? AND series_key = ?", place.LibraryID, place.SeriesKey).Scan(&folder)
	if err != nil {
		return "", fmt.Errorf("finding the folder of show %s: %w", place.SeriesKey, translate(err))
	}
	return folder, nil
}

// keepShowFiles records the files that a job wrote for the show its item is filed with.
func keepShowFiles(ctx context.Context, tx *sql.Tx, itemID int64, files []File) error {
	for _, file := range files {
		if _, err := tx.ExecContext(ctx, `INSERT INTO show_file (library_id, rel_path, series_key, kind, size, modified_at)
			SELECT ?, ?, series_key, ?, ?, ? FROM item WHERE id = ? AND series_key IS NOT NULL
			ON CONFLICT (library_id, rel_path) DO UPDATE SET series_key = excluded.series_key, kind = excluded.kind, size = excluded.size,
				modified_at = excluded.modified_at`,
			file.LibraryID, file.Path, file.Kind, file.Size, millis(file.ModifiedAt), itemID); err != nil {
			return fmt.Errorf("recording %s: %w", file.Path, err)
		}
	}
	return nil
}
