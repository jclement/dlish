package store

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
)

// MoveWork holds a confirmed plan. Only the queue interprets its contents.
type MoveWork struct {
	Seq, ID, Source, Target int64
	Title                   string
	Plan, Journal           []byte
	Recorded, GiveUp        bool
}

type MoveReport struct {
	Total, Moved, Waiting, Deferred int
	Problems                        []string
}

func (s *Store) MoveReport(ctx context.Context) (r MoveReport, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE outcome='moved'), count(*) FILTER (WHERE outcome='' AND retry_at=0),count(*) FILTER (WHERE retry_at>0) FROM refile`).Scan(&r.Total, &r.Moved, &r.Waiting, &r.Deferred)
	if err != nil {
		return r, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT title || ': ' || CASE WHEN problem<>'' THEN problem ELSE outcome END FROM refile WHERE problem<>'' OR outcome NOT IN ('','moved') ORDER BY seq`)
	r.Problems, err = collect(rows, err, func(row scanner) (p string, e error) { e = row.Scan(&p); return })
	return r, err
}

func (s *Store) BeginMove(ctx context.Context, list []MoveWork) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM refile WHERE outcome<>'' AND NOT EXISTS (SELECT 1 FROM refile WHERE outcome='' AND retry_at=0)"); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM refile WHERE retry_at=0)").Scan(&busy); err != nil {
			return err
		}
		if busy {
			return ErrJobOpen
		}
		for _, w := range list {
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM refile WHERE item_id=?)", w.ID).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return ErrJobOpen
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO refile(item_id,title,plan,source,target) VALUES(?,?,?,?,?)", w.ID, w.Title, w.Plan, nullID(w.Source), nullID(w.Target)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) NextMove(ctx context.Context) (w MoveWork, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT seq,item_id,title,plan,journal,recorded,give_up FROM refile WHERE outcome='' AND retry_at=0 ORDER BY seq LIMIT 1`).Scan(&w.Seq, &w.ID, &w.Title, &w.Plan, &w.Journal, &w.Recorded, &w.GiveUp)
	return w, translate(err)
}

func (s *Store) StopMove(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE refile SET source=NULL,target=NULL,plan=x'',outcome='Stopped before this video.' WHERE outcome='' AND journal IS NULL AND started=0`)
	return err
}

// GiveUpMoves releases recorded moves without consulting the old disk.
// Only an interrupted publication needs a worker to undo it.
func (s *Store) GiveUpMoves(ctx context.Context) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM refile WHERE retry_at>0 AND journal IS NULL"); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refile SET outcome='moved',problem='Stopped trying. dlish will not clean up any remaining files. '||replace(problem,'Move paused. ',''),source=NULL,target=NULL,started=0,retry_at=0,plan=x'',journal=NULL WHERE retry_at>0 AND recorded=1`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE refile SET give_up=1,retry_at=0 WHERE retry_at>0")
		return err
	})
}

func (s *Store) FinishMove(ctx context.Context, seq int64, outcome string, notes ...string) error {
	return execOne(ctx, s.db, "UPDATE refile SET source=NULL,target=NULL,started=0,retry_at=0,problem=?,outcome=?,journal=NULL,plan=x'' WHERE seq=? AND outcome=''", strings.Join(notes, " "), outcome, seq)
}

type MoveJournal struct {
	Store *Store
	Seq   int64
}

func (j MoveJournal) Load(ctx context.Context) (b []byte, err error) {
	err = j.Store.db.QueryRowContext(ctx, "SELECT journal FROM refile WHERE seq=? AND outcome=''", j.Seq).Scan(&b)
	return b, err
}

func (j MoveJournal) Save(ctx context.Context, b []byte) error {
	return execOne(ctx, j.Store.db, "UPDATE refile SET journal=?,started=1 WHERE seq=? AND outcome=''", b, j.Seq)
}

// SaveTime records a digest-verified correction only for the destination
// still owned by this recorded move.
func (j MoveJournal) SaveTime(ctx context.Context, entry []byte, name string, shared bool, size int64, before, after time.Time) error {
	return j.Store.inTx(ctx, func(tx *sql.Tx) error {
		if err := execOne(ctx, tx, "UPDATE refile SET journal=? WHERE seq=? AND recorded=1 AND outcome=''", entry, j.Seq); err != nil {
			return err
		}
		query := `UPDATE file SET modified_at=? WHERE rel_path=? AND size=? AND modified_at=?
 AND (library_id,item_id)=(SELECT target,item_id FROM refile WHERE seq=?)`
		if shared {
			query = `UPDATE show_file SET modified_at=? WHERE rel_path=? AND size=? AND modified_at=?
 AND library_id=(SELECT target FROM refile WHERE seq=?)`
		}
		return execOne(ctx, tx, query, millis(after), name, size, millis(before), j.Seq)
	})
}

func (s *Store) MoveBusy(ctx context.Context, id int64) (bool, error) { return moveBusy(ctx, s.db, id) }
func moveBusy(ctx context.Context, q querier, id int64) (busy bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deletion_item WHERE item_id=? AND outcome='')
 OR EXISTS(SELECT 1 FROM job WHERE item_id=? AND state IN ('queued','running','waiting','needs_user'))
 OR NOT EXISTS(SELECT 1 FROM item WHERE id=? AND state='have')`, id, id, id).Scan(&busy)
	return busy, err
}

// FileAliases includes show files and old copies too. A nested library can
// give a file a second name even when the two relative paths differ.
func (s *Store) FileAliases(ctx context.Context, file File) ([]File, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT library_id,rel_path FROM file WHERE size=? AND NOT (library_id=? AND rel_path=?)
 UNION ALL SELECT library_id,rel_path FROM show_file WHERE size=? AND NOT (library_id=? AND rel_path=?)`, file.Size, file.LibraryID, file.Path, file.Size, file.LibraryID, file.Path)
	return collect(rows, err, func(row scanner) (f File, e error) { e = row.Scan(&f.LibraryID, &f.Path); return })
}

type Replacement struct {
	Work                             MoveWork
	Season, Episode                  int
	SiteNumbers                      bool
	Before, After, Shared, OldShared []File
	Route                            Route
	Folder, Key, OldFolder           string
}

// RecordMove switches every file, the route and the recovery phase together.
// A deletion or a new subtitle search while the copy ran wins this race.
func (s *Store) RecordMove(ctx context.Context, r Replacement) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		id := r.Work.ID
		busy, err := moveBusy(ctx, tx, id)
		if err != nil {
			return err
		}
		if busy {
			return ErrJobOpen
		}
		files, err := listFiles(ctx, tx, id)
		if err != nil {
			return err
		}
		if !slices.Equal(files, r.Before) {
			return ErrJobOpen
		}
		if err = recordMoveShow(ctx, tx, r); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM file WHERE item_id=? AND kind<>'old'", id); err != nil {
			return err
		}
		for _, f := range r.After {
			if _, err = tx.ExecContext(ctx, `INSERT INTO file(item_id,library_id,rel_path,kind,size,profile_id,found,modified_at) VALUES(?,?,?,?,?,?,0,?)`, id, f.LibraryID, f.Path, f.Kind, f.Size, nullID(f.ProfileID), millis(f.ModifiedAt)); err != nil {
				return err
			}
		}
		if err = execOne(ctx, tx, "UPDATE item SET library_id=?,rule_id=?,route_reason=? WHERE id=? AND state='have'", r.Route.LibraryID, nullID(r.Route.RuleID), r.Route.Reason, id); err != nil {
			return err
		}
		if r.Folder != "" && r.Before[0].LibraryID != r.Route.LibraryID {
			if err = moveShelf(ctx, tx, r.Key, r.Before[0].LibraryID, r.Route.LibraryID); err != nil {
				return err
			}
		}
		return execOne(ctx, tx, "UPDATE refile SET recorded=1 WHERE seq=? AND outcome='' AND journal IS NOT NULL", r.Work.Seq)
	})
}

func (s *Store) ForgetMove(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM refile WHERE outcome<>'' AND NOT EXISTS (SELECT 1 FROM refile WHERE outcome='' AND retry_at=0)")
	return err
}

func (s *Store) MadeFolder(ctx context.Context, id int64, name, identity string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO made_folder(library_id,rel_path,identity) VALUES(?,?,?)
 ON CONFLICT(library_id,rel_path) DO UPDATE SET identity=excluded.identity`, id, name, identity)
	return err
}

func (s *Store) FolderIdentity(ctx context.Context, id int64, name string) (identity string, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT identity FROM made_folder WHERE library_id=? AND rel_path=?", id, name).Scan(&identity)
	return identity, translate(err)
}

func (s *Store) ForgetFolder(ctx context.Context, id int64, name, identity string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM made_folder WHERE library_id=? AND rel_path=? AND identity=?", id, name, identity)
	return err
}

func recordMoveShow(ctx context.Context, tx *sql.Tx, r Replacement) error {
	id := r.Work.ID
	var err error
	if r.Episode > 0 {
		item, err := getItem(ctx, tx, id)
		if err != nil {
			return err
		}
		if item.Episode == 0 {
			numbering, err := numberingOf(ctx, tx, r.Key, r.SiteNumbers, item.Media)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "INSERT INTO series(series_key,numbering) VALUES(?,?) ON CONFLICT DO NOTHING", r.Key, numbering); err != nil {
				return err
			}
			if err = execOne(ctx, tx, "UPDATE item SET series_key=?,season=?,episode=? WHERE id=? AND episode IS NULL", r.Key, r.Season, r.Episode, id); err != nil {
				return err
			}
		} else if item.SeriesKey != r.Key || item.Season != r.Season || item.Episode != r.Episode {
			return ErrDuplicate
		}
	}
	// Do not take shared artwork away from a new arrival, or from an
	// episode that could not move after the preview.
	if len(r.OldShared) > 0 || r.Folder != "" && r.OldFolder != "" && r.Folder != r.OldFolder {
		if err = showReady(ctx, tx, r.Key, id, r.Before[0].LibraryID, r.Route.LibraryID, r.Folder); err != nil {
			return err
		}
	}
	if r.Folder != "" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO show_folder(library_id,series_key,folder,folder_key) VALUES(?,?,?,?)
 ON CONFLICT(library_id,series_key) DO NOTHING`, r.Route.LibraryID, r.Key, r.Folder, strings.ToLower(r.Folder)); err != nil {
			return err
		}
		if err = execOne(ctx, tx, `UPDATE show_folder SET folder=?,folder_key=? WHERE library_id=? AND series_key=? AND folder IN (?,?)`, r.Folder, strings.ToLower(r.Folder), r.Route.LibraryID, r.Key, r.Folder, r.OldFolder); err != nil {
			return err
		}
	}
	for _, f := range r.OldShared {
		if err = execOne(ctx, tx, "DELETE FROM show_file WHERE library_id=? AND series_key=? AND rel_path=? AND size=? AND modified_at=?", f.LibraryID, r.Key, f.Path, f.Size, millis(f.ModifiedAt)); err != nil {
			return err
		}
	}
	for _, f := range r.Shared {
		if _, err = tx.ExecContext(ctx, "INSERT INTO show_file(library_id,series_key,rel_path,kind,size,modified_at) VALUES(?,?,?,?,?,?)", f.LibraryID, r.Key, f.Path, f.Kind, f.Size, millis(f.ModifiedAt)); err != nil {
			return err
		}
	}

	return nil
}

// PendingRename protects files whose only current name may be in the journal
// until recovery has finished checking and cleaning up both libraries.
func (s *Store) PendingRename(ctx context.Context, id int64) (bool, error) {
	var pending bool
	err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM refile WHERE item_id=? AND (started=1 OR journal IS NOT NULL) AND outcome='')", id).Scan(&pending)
	return pending, err
}

// A parked row keeps both library references, the plan and the journal.
// It survives Stop, dismissal and the next batch.
func (s *Store) DeferMove(ctx context.Context, seq int64, why string) error {
	return execOne(ctx, s.db, "UPDATE refile SET started=1,retry_at=?,problem=? WHERE seq=? AND outcome=''", s.now().Add(10*time.Minute).UnixMilli(), why, seq)
}

func (s *Store) RetryMoves(ctx context.Context, all bool) error {
	_, err := s.db.ExecContext(ctx, "UPDATE refile SET retry_at=0,problem='' WHERE retry_at>0 AND (? OR retry_at<=?)", all, s.now().UnixMilli())
	return err
}

func (s *Store) StartMoveItem(ctx context.Context, seq int64) error {
	return execOne(ctx, s.db, "UPDATE refile SET started=1,retry_at=0,problem='' WHERE seq=? AND outcome=''", seq)
}

func (s *Store) MoveBySeq(ctx context.Context, seq int64) (w MoveWork, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT seq,item_id,title,plan,journal,recorded,give_up FROM refile WHERE seq=? AND outcome=''", seq).Scan(&w.Seq, &w.ID, &w.Title, &w.Plan, &w.Journal, &w.Recorded, &w.GiveUp)
	return w, translate(err)
}

// ReadyMoves returns only identifiers. A large batch can contain many NFOs.
func (s *Store) ReadyMoves(ctx context.Context) ([]MoveWork, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT seq,item_id,source,target FROM refile WHERE outcome='' AND retry_at=0 ORDER BY seq")
	return collect(rows, err, func(row scanner) (w MoveWork, e error) { e = row.Scan(&w.Seq, &w.ID, &w.Source, &w.Target); return })
}

// ShowReady runs before moving shared files and again in the record transaction.
// A previous episode may have been set aside since the preview.
func (s *Store) ShowReady(ctx context.Context, key string, id, from, to int64, folder string) error {
	return showReady(ctx, s.db, key, id, from, to, folder)
}

func showReady(ctx context.Context, q querier, key string, id, from, to int64, folder string) error {
	var left bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM item i JOIN file f ON f.item_id=i.id
 WHERE i.series_key=? AND i.id<>? AND i.state IN ('have','wanted') AND f.kind='media' AND f.library_id=?
 AND (?<>f.library_id OR substr(f.rel_path,1,length(?)+1)<>?||'/'))`, key, id, from, to, folder, folder).Scan(&left)
	if err != nil {
		return err
	}
	if left {
		return ErrJobOpen
	}
	return nil
}
