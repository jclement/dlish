// Deleting whole shows and many videos at once, as a person asked for it.
//
// findDoom decides what a request covers, for the question before it and for the deletion itself, so the two
// cannot differ. BeginDeletion only notes what is to go. The queue then deletes one video after another with
// DeleteItem, however long that takes. This file changes no disk.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
	LibraryID int64
	State     model.ItemState
	// IsQueued is set if it has an unfinished download, and IsFiling if that has begun to put files into the
	// library, or stopped half way.
	IsQueued, IsFiling bool
	// WantedBy names other shows that want it as well.
	WantedBy []string
	// IsAsked is set if it is in a show that goes as a whole, but a person had asked for this very video.
	IsAsked bool
}

// NeedsChoice reports whether the video goes only if a person says so for it.
func (c Candidate) NeedsChoice() bool { return len(c.WantedBy) > 0 || c.IsAsked }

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

// openJobs are the states of an unfinished download.
const openJobs = "('queued', 'running', 'waiting', 'needs_user')"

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
		SELECT i.id, i.title, (SELECT COALESCE(SUM(size), 0) FROM file WHERE item_id = i.id), i.published_at, COALESCE(i.library_id, 0), i.state,
			job.id IS NOT NULL, EXISTS (SELECT 1 FROM filing_journal WHERE job_id = job.id),
			-- Whoever picks a video knows the show it is filed with. A whole show has no say in its own videos.
			(SELECT json_group_array(DISTINCT s.title) FROM show_entry e JOIN show s ON s.id = e.show_id
				WHERE e.item_id = i.id AND e.wanted = 1 AND s.id NOT IN (SELECT id FROM whole)
					AND (i.id NOT IN (SELECT id FROM picked) OR s.id IS NOT i.show_id AND (i.show_id IS NOT NULL OR s.source <> 'channel'))),
			-- A show of nothing but pasted videos has no others to tell them from. All of a list downloaded once was asked for.
			i.asked = 1 AND i.id NOT IN (SELECT id FROM picked) AND EXISTS (SELECT 1 FROM whole)
				AND (i.show_id IS NULL OR EXISTS (SELECT 1 FROM show s WHERE s.id = i.show_id AND s.subscribed = 1))
		FROM covered JOIN item i ON i.id = covered.id
		LEFT JOIN job ON job.item_id = i.id AND job.state IN `+openJobs+`
		WHERE i.state IN ('have', 'missing') OR job.id IS NOT NULL
		ORDER BY i.channel COLLATE NOCASE, i.series_key, i.season, i.episode, i.published_at, i.id`, encoded...)
	return collect(rows, err, scanCandidate)
}

func scanCandidate(row scanner) (one Candidate, err error) {
	var published sql.NullInt64
	var wantedBy string
	if err := row.Scan(&one.ItemID, &one.Title, &one.Bytes, &published, &one.LibraryID, &one.State, &one.IsQueued, &one.IsFiling,
		&wantedBy, &one.IsAsked); err != nil {
		return one, err
	}
	one.PublishedAt = fromMillis(published)
	return one, json.Unmarshal([]byte(wantedBy), &one.WantedBy)
}

// ---- Beginning ----

// BeginDeletion notes what is to be deleted: check gets what the scope covers and returns the videos that go, or
// an error, and then nothing changes. All else happens at once: the subscriptions of whole shows end, videos
// that wait or are being downloaded leave the queue and count as deleted, and those with files wait for
// NextDeletion. It returns the jobs it ended, whose workers do not know yet.
//
// It returns ErrFiling if a chosen video is just being filed.
func (s *Store) BeginDeletion(ctx context.Context, scope Scope, check func(Doom) ([]int64, error)) (ended []Job, err error) {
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
		goes := make(map[int64]bool, len(chosen))
		for _, id := range chosen {
			goes[id] = true
		}
		for _, video := range doom.Videos {
			if !goes[video.ItemID] {
				continue
			}
			if job, err := s.doom(ctx, tx, video); err != nil {
				return fmt.Errorf("item %d: %w", video.ItemID, err)
			} else if job != nil {
				ended = append(ended, *job)
			}
		}
		return endShows(ctx, tx, doom)
	})
	if err != nil {
		return nil, fmt.Errorf("beginning to delete: %w", err)
	}
	return ended, nil
}

// doom takes one video out of the queue, or else has its files wait for deletion.
func (s *Store) doom(ctx context.Context, tx *sql.Tx, video Candidate) (*Job, error) {
	if !video.IsQueued {
		_, err := tx.ExecContext(ctx, `INSERT INTO deletion_item (item_id) VALUES (?)
			ON CONFLICT (item_id) DO UPDATE SET outcome = ''`, video.ItemID)
		return nil, err
	}
	if video.IsFiling {
		return nil, ErrFiling
	}
	job, err := openJob(ctx, tx, video.ItemID)
	if err != nil {
		return nil, err
	}
	if err := s.cancelJob(ctx, tx, job.ID); err != nil {
		return nil, err
	}
	return &job, s.bury(ctx, tx, video.ItemID)
}

// endShows ends the subscriptions of whole shows. They want nothing any more, so they keep no video that
// another one lists. What stays in the queue for another show is then filed with that one.
func endShows(ctx context.Context, tx *sql.Tx, doom Doom) error {
	for _, show := range doom.Shows {
		for _, change := range []string{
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
	OutcomeGone  Outcome = "gone"
	OutcomeKept  Outcome = "kept"  // its own file is not there as dlish left it, so all of it stays
	OutcomeStuck Outcome = "stuck" // it counts as deleted, but some files could not be deleted yet
)

// Deletion is how far the deleting is.
type Deletion struct {
	Total, Waiting, Kept, Stuck int
}

// GetDeletion returns how far the deleting is. All is zero if there is none, and none to report on.
func (s *Store) GetDeletion(ctx context.Context) (deletion Deletion, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(outcome = ''), 0), COALESCE(SUM(outcome = 'kept'), 0), COALESCE(SUM(outcome = 'stuck'), 0)
		FROM deletion_item`).Scan(&deletion.Total, &deletion.Waiting, &deletion.Kept, &deletion.Stuck)
	if err != nil {
		return deletion, fmt.Errorf("reading how far deleting is: %w", err)
	}
	return deletion, nil
}

// WaitingDeletions returns the videos that are still to be deleted, in the order they came to be known.
func (s *Store) WaitingDeletions(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT item_id FROM deletion_item WHERE outcome = '' ORDER BY item_id")
	ids, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for videos to delete: %w", err)
	}
	return ids, nil
}

// NoteDeletion records what became of a video. Once none waits and none needs explaining, all is forgotten.
func (s *Store) NoteDeletion(ctx context.Context, itemID int64, outcome Outcome) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE deletion_item SET outcome = ? WHERE item_id = ?", outcome, itemID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM deletion_item WHERE NOT EXISTS (SELECT 1 FROM deletion_item WHERE outcome <> 'gone')")
		return err
	})
	if err != nil {
		return fmt.Errorf("noting that item %d was deleted: %w", itemID, err)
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
	return err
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
		// A video that is missing may be on another disk, so it counts while its files are on record.
		const its = "SELECT 1 FROM item i WHERE i.library_id = d.library_id AND i.series_key = d.series_key AND "
		const isThere = "(i.state = 'have' OR EXISTS (SELECT 1 FROM file WHERE item_id = i.id))"
		if _, err := tx.ExecContext(ctx, `DELETE FROM deletion_show AS d WHERE EXISTS (`+its+isThere+` AND i.state <> 'deleted'
				AND NOT EXISTS (SELECT 1 FROM deletion_item WHERE item_id = i.id AND outcome = ''))
			OR EXISTS (`+its+`EXISTS (SELECT 1 FROM job WHERE item_id = i.id AND state IN `+openJobs+`))`); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT d.library_id, d.series_key, f.folder FROM deletion_show d
			JOIN show_folder f ON f.library_id = d.library_id AND f.series_key = d.series_key WHERE NOT EXISTS (`+its+isThere+`)`)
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
