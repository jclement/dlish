// Jobs that fetch subtitles for videos that are already filed.
//
// Such a video stays in state "have" throughout, whatever becomes of the job.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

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
// refused with ErrNotFound.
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
		_, err = tx.ExecContext(ctx, `UPDATE job SET state = 'queued', priority = ?, attempt = 0, run_after = ?, sub_langs = ?, auto_subs = ?,
			error_class = '', error_text = '', error_detail = '', updated_at = ? WHERE id = ? AND state <> 'running'`,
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

// AskAllSubtitles queues the same for every filed video of a shelf that has no subtitles and no unfinished job. It
// passes over those whose site had none in these languages before. siteOf turns Media.Site into NewJob.Site.
func (s *Store) AskAllSubtitles(ctx context.Context, of Shelf, want Subtitles, siteOf func(string) string) (asked AskedSubtitles, err error) {
	langs, err := toJSON(want.Langs)
	if err != nil {
		return asked, err
	}
	type bare struct {
		id      int64
		site    string
		isKnown bool
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(json_extract(media_json, '$.Site'), ''),
				NOT EXISTS (SELECT 1 FROM json_each(?) AS lang WHERE NOT EXISTS
					(SELECT 1 FROM no_subtitles WHERE item_id = item.id AND lang = lang.value AND auto >= ?))
			FROM item WHERE state = 'have'
				AND (library_id = ? OR id IN (SELECT item_id FROM show_entry WHERE show_id = ?))
				AND NOT EXISTS (SELECT 1 FROM file WHERE item_id = item.id AND kind = 'subtitle')
				AND NOT EXISTS (SELECT 1 FROM job WHERE item_id = item.id AND state IN ('queued', 'running', 'waiting', 'needs_user'))
			ORDER BY published_at DESC, id`, langs, want.Auto, of.LibraryID, of.ShowID)
		found, err := collect(rows, err, func(row scanner) (one bare, err error) {
			err = row.Scan(&one.id, &one.site, &one.isKnown)
			return one, err
		})
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		for _, one := range found {
			if one.isKnown {
				asked.Known++
				continue
			}
			if err := insertSubtitles(ctx, tx, one.id, PriorityBackfill, siteOf(one.site), langs, want.Auto, now); err != nil {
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

// CompleteSubtitles ends a running job with the files it added to its video. Without any it notes that the site
// has none. The video itself does not count as changed, so it does not come up as newly arrived.
//
// A file marked Found was there before. If it is on record already, that record stays.
func (s *Store) CompleteSubtitles(ctx context.Context, job Job, files []File) error {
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
		if len(files) > 0 {
			// What was missing before does not matter any more, as asking for many passes over this one now.
			if _, err := tx.ExecContext(ctx, "DELETE FROM no_subtitles WHERE item_id = ?", job.ItemID); err != nil {
				return err
			}
		} else {
			for _, lang := range job.Subtitles.Langs {
				if _, err := tx.ExecContext(ctx, `INSERT INTO no_subtitles (item_id, lang, auto) VALUES (?, ?, ?)
					ON CONFLICT (item_id, lang) DO UPDATE SET auto = max(auto, excluded.auto)`, job.ItemID, lang, job.Subtitles.Auto); err != nil {
					return err
				}
			}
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
// record is deleted and not changed, because the triggers of the search go by that.
func addFile(ctx context.Context, tx *sql.Tx, itemID int64, file File) error {
	if !file.Found {
		if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE library_id = ? AND rel_path = ?", file.LibraryID, file.Path); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO file (item_id, library_id, rel_path, kind, size, profile_id, found, modified_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (library_id, rel_path) DO NOTHING`,
		itemID, file.LibraryID, file.Path, file.Kind, file.Size, nullID(file.ProfileID), file.Found, millis(file.ModifiedAt))
	return err
}

// HasNoSubtitles reports whether an item's site had no subtitles when dlish last asked, in some language.
func (s *Store) HasNoSubtitles(ctx context.Context, itemID int64) (found bool, err error) {
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM no_subtitles WHERE item_id = ?)", itemID).Scan(&found); err != nil {
		return false, fmt.Errorf("looking for subtitles of item %d: %w", itemID, err)
	}
	return found, nil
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
