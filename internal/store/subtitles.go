// Jobs that fetch subtitles for videos that are already filed.
//
// Such a video stays in state "have" throughout, whatever becomes of the job.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/jclement/dlish/internal/model"
)

// Subtitles says which subtitles to fetch.
type Subtitles struct {
	Langs []string // as in model.Profile.SubLangs
	Auto  bool     // machine-made ones will do where there are no others
}

// Shelf is a whole set of videos: those a show lists, or those in a library. Exactly one is set.
type Shelf struct {
	ShowID    int64
	LibraryID int64
}

// AskedSubtitles is what came of asking for every video of a shelf.
type AskedSubtitles struct {
	Queued int
	// Known is how many were passed over because their site had none when dlish asked before.
	Known int
}

// AskSubtitles queues fetching subtitles for one filed video, whatever was found before. A job for it that waits
// or has stopped starts afresh with the new wishes; one that runs is left alone. A video that is not filed is
// refused with ErrNotFound, and one that someone agreed to delete with ErrDoomed: this is no wish to keep it.
func (s *Store) AskSubtitles(ctx context.Context, itemID int64, want Subtitles, site string) error {
	langs, err := toJSON(want.Langs)
	if err != nil {
		return err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		item, err := getItem(ctx, tx, itemID)
		if err != nil {
			return err
		}
		if item.State != model.ItemHave {
			return ErrNotFound
		}
		if isDoomed, err := isDoomed(ctx, tx, itemID); err != nil {
			return err
		} else if isDoomed {
			return ErrDoomed
		}
		now := s.now().UnixMilli()
		job, err := openJob(ctx, tx, itemID)
		if errors.Is(err, ErrNotFound) {
			return insertSubtitles(ctx, tx, itemID, PriorityNew, site, langs, want.Auto, now)
		}
		if err != nil {
			return err
		}
		if job.Kind != JobSubtitles {
			return ErrJobOpen
		}
		_, err = tx.ExecContext(ctx, "UPDATE job SET "+afresh+`, priority = ?, run_after = ?, sub_langs = ?, auto_subs = ?, updated_at = ? WHERE id = ? AND state <> 'running'`,
			PriorityNew, now, langs, want.Auto, now, job.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("asking for subtitles of item %d: %w", itemID, err)
	}
	return nil
}

func insertSubtitles(ctx context.Context, tx *sql.Tx, itemID int64, priority int, site, langs string, auto bool, now int64) error {
	_, err := insert(ctx, tx, `INSERT INTO job
		(item_id, kind, state, priority, site, attempt, run_after, sub_langs, auto_subs, error_class, error_text, error_detail, ytdlp_version, created_at, updated_at)
		VALUES (?, ?, 'queued', ?, ?, 0, ?, ?, ?, '', '', '', '', ?, ?)`,
		itemID, JobSubtitles, priority, site, now, langs, auto, now, now)
	return err
}

// MissingSubtitles are the languages that dlish asked for and did not get.
type MissingSubtitles struct {
	None []string // the site has none
	Lost []string // there may be some, but they did not come
}

// AskAllSubtitles queues the same for every filed video of a shelf that has no subtitles and no unfinished job. It
// passes over those whose site had none in these languages before. For a video that has some it asks only for those
// of these languages that did not come before. One that is to be deleted is left out. siteOf turns Media.Site into NewJob.Site.
func (s *Store) AskAllSubtitles(ctx context.Context, of Shelf, want Subtitles, siteOf func(string) string) (asked AskedSubtitles, err error) {
	langs, err := toJSON(want.Langs)
	if err != nil {
		return asked, err
	}
	type bare struct {
		id      int64
		site    string
		isKnown bool
		lost    string // languages as in the column sub_langs
		hasSome bool
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(json_extract(media_json, '$.Site'), ''),
				NOT EXISTS (SELECT 1 FROM json_each(?) AS lang WHERE NOT EXISTS
					(SELECT 1 FROM no_subtitles WHERE item_id = item.id AND lang = lang.value AND auto >= ? AND is_lost = 0)),
				(SELECT json_group_array(lang) FROM no_subtitles WHERE item_id = item.id AND is_lost = 1
					AND lang IN (SELECT value FROM json_each(?))) AS lost,
				EXISTS (SELECT 1 FROM file WHERE item_id = item.id AND kind = 'subtitle') AS has_some
			FROM item WHERE state = 'have'
				AND (NOT has_some OR lost <> '[]')
				AND (library_id = ? OR id IN (SELECT item_id FROM show_entry WHERE show_id = ?))
				AND NOT EXISTS (SELECT 1 FROM job WHERE item_id = item.id AND state IN `+openJobs+`)
				AND NOT EXISTS (SELECT 1 FROM deletion_item WHERE item_id = item.id AND outcome = '')
			ORDER BY published_at DESC, id`, langs, want.Auto, langs, of.LibraryID, of.ShowID)
		found, err := collect(rows, err, func(row scanner) (one bare, err error) {
			err = row.Scan(&one.id, &one.site, &one.isKnown, &one.lost, &one.hasSome)
			return one, err
		})
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		for _, one := range found {
			wanted := langs
			switch {
			case one.hasSome:
				wanted = one.lost
			case one.isKnown:
				asked.Known++
				continue
			}
			if err := insertSubtitles(ctx, tx, one.id, PriorityBackfill, siteOf(one.site), wanted, want.Auto, now); err != nil {
				return err
			}
			asked.Queued++
		}
		return nil
	})
	if err != nil {
		return AskedSubtitles{}, fmt.Errorf("asking for all subtitles: %w", err)
	}
	return asked, nil
}

// CompleteSubtitles ends a running job with the files it added to its video, and notes which languages did not come.
// Without any files the site has none in any of them. The video itself does not count as changed, so it does not come
// up as newly arrived.
//
// A file marked Found was there before. If it is on record already, that record stays.
func (s *Store) CompleteSubtitles(ctx context.Context, job Job, files []File, missing MissingSubtitles) error {
	if len(files) == 0 {
		missing = MissingSubtitles{None: job.Subtitles.Langs}
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.changeLeased(ctx, tx, job, `state = 'done', error_class = '', error_text = '', error_detail = '',
			lease_token = NULL, lease_until = NULL`); err != nil {
			return err
		}
		for _, file := range files {
			if err := addFile(ctx, tx, job.ItemID, file); err != nil {
				return fmt.Errorf("recording %s: %w", file.Path, err)
			}
		}
		if err := noteMissing(ctx, tx, job, missing); err != nil {
			return err
		}
		// The site answered, so searches take their usual turn again.
		if _, err := tx.ExecContext(ctx, "DELETE FROM subtitles_pause WHERE site = ?", job.Site); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM filing_journal WHERE job_id = ?", job.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("completing job %d: %w", job.ID, err)
	}
	return nil
}

// addFile records one more file of an item. A new file at a path on record means the old one was gone. The old
// record is deleted and not changed, because the triggers of the search go by that. One that is there and was left from
// an earlier copy of the video belongs to this copy from now on.
func addFile(ctx context.Context, tx *sql.Tx, itemID int64, file File) error {
	isFound, err := isFound(ctx, tx, itemID, file)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE library_id = ? AND rel_path = ? AND (NOT ? OR kind = 'old')",
		file.LibraryID, file.Path, file.Found); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO file (item_id, library_id, rel_path, kind, size, profile_id, found, modified_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (library_id, rel_path) DO NOTHING`,
		itemID, file.LibraryID, file.Path, file.Kind, file.Size, nullID(file.ProfileID), isFound, millis(file.ModifiedAt))
	return err
}

// noteMissing replaces what is known about the languages a job asked for.
func noteMissing(ctx context.Context, tx *sql.Tx, job Job, missing MissingSubtitles) error {
	for _, lang := range job.Subtitles.Langs {
		isLost := slices.Contains(missing.Lost, lang)
		if !isLost && !slices.Contains(missing.None, lang) {
			if _, err := tx.ExecContext(ctx, "DELETE FROM no_subtitles WHERE item_id = ? AND lang = ?", job.ItemID, lang); err != nil {
				return err
			}
			continue
		}
		// Whoever has no machine-made ones has no others, so that stays known.
		if _, err := tx.ExecContext(ctx, `INSERT INTO no_subtitles (item_id, lang, auto, is_lost) VALUES (?, ?, ?, ?)
			ON CONFLICT (item_id, lang) DO UPDATE SET is_lost = excluded.is_lost,
				auto = CASE WHEN is_lost OR excluded.is_lost THEN excluded.auto ELSE max(auto, excluded.auto) END`,
			job.ItemID, lang, job.Subtitles.Auto, isLost); err != nil {
			return err
		}
	}
	return nil
}

// ListMissingSubtitles returns the languages that dlish asked for before and that an item still lacks.
func (s *Store) ListMissingSubtitles(ctx context.Context, itemID int64) (missing MissingSubtitles, err error) {
	type note struct {
		lang   string
		isLost bool
	}
	rows, err := s.db.QueryContext(ctx, "SELECT lang, is_lost FROM no_subtitles WHERE item_id = ? ORDER BY lang", itemID)
	notes, err := collect(rows, err, func(row scanner) (one note, err error) {
		err = row.Scan(&one.lang, &one.isLost)
		return one, err
	})
	if err != nil {
		return missing, fmt.Errorf("looking for subtitles that item %d lacks: %w", itemID, err)
	}
	for _, one := range notes {
		if one.isLost {
			missing.Lost = append(missing.Lost, one.lang)
		} else {
			missing.None = append(missing.None, one.lang)
		}
	}
	return missing, nil
}

// endSearch cancels an open search for subtitles, because its video is to be deleted, and returns it. One that has
// begun to put files into the library is left alone, since they must be taken back first: see queue.Cancel.
func (s *Store) endSearch(ctx context.Context, tx *sql.Tx, itemID int64) (ended *Job, err error) {
	job, err := openJob(ctx, tx, itemID)
	if errors.Is(err, ErrNotFound) || err == nil && job.Kind != JobSubtitles {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var isFiling bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM filing_journal WHERE job_id = ?)", job.ID).Scan(&isFiling); err != nil || isFiling {
		return nil, err
	}
	return &job, s.cancelJob(ctx, tx, job.ID)
}

// DropJob ends a running job that has nothing left to do, because its video is gone. What it filed must have been
// taken back.
func (s *Store) DropJob(ctx context.Context, job Job) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.changeLeased(ctx, tx, job, "state = 'cancelled', error_class = 'cancelled', lease_token = NULL, lease_until = NULL"); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM filing_journal WHERE job_id = ?", job.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("dropping job %d: %w", job.ID, err)
	}
	return nil
}
