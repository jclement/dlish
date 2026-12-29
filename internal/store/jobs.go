// The download queue and the filing journal.
//
// A worker holds a job through a lease: a random token and an end time it keeps moving forward.
// Every change a worker makes names its token, so one that stalled past its lease cannot disturb
// the worker that took over.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var (
	// ErrNoJob means nothing can run now.
	ErrNoJob = errors.New("no job is ready to run")
	// ErrLeaseLost means the job was cancelled, or its lease ran out and it went back to the
	// queue. The worker must stop and leave the job alone.
	ErrLeaseLost = errors.New("this job no longer belongs to this worker")
	// ErrFiling means files are being moved into a library, which must be finished, not abandoned.
	ErrFiling = errors.New("this download is being filed and can no longer be cancelled")
)

// Kinds of job.
const (
	// RecordingSite reserves the existing one-per-site slot across all streams.
	// It cannot be a web host. The actual host stays on the item.
	RecordingSite = ":recording"
	JobDownload   = "download"
	JobSubtitles  = "subtitles" // for a video that is filed already: see AskSubtitles
)

// Priorities. Whatever a person pasted goes first, and nothing waits for an old channel to be fetched.
const (
	PriorityPasted   = 0
	PriorityNew      = -1 // found by a check
	PriorityBackfill = -2 // chosen together, when a show was added
)

// inTurn is SQL for the order in which jobs run. Subtitles go before downloads of the same priority: they take
// moments, and an old channel can take weeks. Where the site refused lately they go last, however many wait, so
// that they cannot use up every hour between two refusals. One that a person asked for by itself keeps its place.
//
// From a refusal until the site serves something again, whoever was refused least goes first. Otherwise a few videos
// that are always refused could take every turn between them, and nobody would learn that the site serves others.
const inTurn = `(job.kind = 'subtitles' AND job.priority <= -2
		AND job.site IN (SELECT site FROM subtitles_pause WHERE goes_last = 1)),
	CASE WHEN job.site IN (SELECT site FROM site_pause)
		OR job.kind = 'subtitles' AND job.site IN (SELECT site FROM subtitles_pause) THEN job.refusals ELSE 0 END,
	priority DESC, kind DESC, id`

// Job is one download, or one search for subtitles, waiting, running or finished. Finished jobs are the history.
type Job struct {
	ID       int64
	ItemID   int64
	Kind     string
	State    model.JobState
	Priority int    // higher runs first
	Site     string // at most one job runs per site
	Attempt  int    // failures that counted so far, without refusals
	// Refusals is how often the site refused this job because dlish asks too much, and OwnRefusals how many of those
	// were about this very video. See AnsweredOthers.
	Refusals    int
	OwnRefusals int
	refusedAt   sql.NullInt64
	RunAfter    time.Time
	// ProfileID is the quality chosen for this download. Zero means the library's.
	ProfileID int64
	Subtitles Subtitles // what to fetch, for JobSubtitles

	LeaseUntil time.Time // zero unless running
	leaseToken string

	ErrorClass   model.ErrorClass
	ErrorText    string // a sentence for a person
	ErrorDetail  string // yt-dlp's own words
	YtdlpVersion string
	CreatedAt    time.Time
	UpdatedAt    time.Time
	// IsNoted means it stopped at a members-only video of a subscription. The subscription counts those,
	// and nobody is asked about each one.
	IsNoted bool
}

const jobColumns = `id, item_id, kind, state, priority, site, attempt, run_after, lease_token, lease_until, error_class, error_text,
	error_detail, profile_id, ytdlp_version, created_at, updated_at, sub_langs, auto_subs, refusals, own_refusals, refused_at, ` + isNoted

func scanJob(row scanner) (Job, error) {
	var job Job
	var runAfter, leaseUntil, profile, created, updated sql.NullInt64
	var token sql.NullString
	var langs string
	err := row.Scan(&job.ID, &job.ItemID, &job.Kind, &job.State, &job.Priority, &job.Site, &job.Attempt, &runAfter, &token, &leaseUntil,
		&job.ErrorClass, &job.ErrorText, &job.ErrorDetail, &profile, &job.YtdlpVersion, &created, &updated,
		&langs, &job.Subtitles.Auto, &job.Refusals, &job.OwnRefusals, &job.refusedAt, &job.IsNoted)
	job.RunAfter, job.LeaseUntil, job.leaseToken = fromMillis(runAfter), fromMillis(leaseUntil), token.String
	job.CreatedAt, job.UpdatedAt, job.ProfileID = fromMillis(created), fromMillis(updated), profile.Int64
	if err != nil {
		return job, translate(err)
	}
	return job, json.Unmarshal([]byte(langs), &job.Subtitles.Langs)
}

// ---- Adding and looking ----

// NewJob describes a download to queue.
type NewJob struct {
	ItemID   int64
	Priority int
	Site     string    // what the one-at-a-time limit applies to, usually Media.Site
	RunAfter time.Time // zero means now
	// ProfileID is a quality for this download only. Zero uses the library's.
	ProfileID int64
}

// EnqueueJob queues a download. If the item already has an open job, that one comes back and
// created is false. An item that is not wanted is refused with ErrTombstone.
func (s *Store) EnqueueJob(ctx context.Context, request NewJob) (job Job, created bool, err error) {
	if request.Site == "" {
		return job, false, errors.New("queueing a download: a job needs a site")
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		item, err := getItem(ctx, tx, request.ItemID)
		if err != nil {
			return err
		}
		if job, err = openJob(ctx, tx, request.ItemID); !errors.Is(err, ErrNotFound) {
			return err
		}
		if item.State != model.ItemWanted {
			return ErrTombstone
		}
		now := s.now()
		runAfter := request.RunAfter
		if runAfter.IsZero() {
			runAfter = now
		}
		id, err := insertJob(ctx, tx, request, runAfter.UnixMilli(), now.UnixMilli())
		if err != nil {
			return err
		}
		if request.Site == RecordingSite && item.Media.LiveStatus == model.LiveUpcoming && item.Media.StartsAt.After(now) {
			if err := execOne(ctx, tx, `UPDATE job SET state='waiting',run_after=?,error_class=?,error_text=? WHERE id=?`,
				item.Media.StartsAt.UnixMilli(), model.ErrNotLiveYet, "Waiting for the stream to start.", id); err != nil {
				return err
			}
		}
		created = true
		job, err = getJob(ctx, tx, id)
		return err
	})
	if err != nil {
		return job, false, fmt.Errorf("queueing item %d: %w", request.ItemID, err)
	}
	return job, created, nil
}

// insertJob takes both times in milliseconds.
func insertJob(ctx context.Context, q querier, request NewJob, runAfter, now int64) (int64, error) {
	return insert(ctx, q, `INSERT INTO job
		(item_id, kind, state, priority, site, attempt, run_after, profile_id, error_class, error_text, error_detail, ytdlp_version, created_at, updated_at)
		VALUES (?, ?, 'queued', ?, ?, 0, ?, ?, '', '', '', '', ?, ?)`,
		request.ItemID, JobDownload, request.Priority, request.Site, runAfter, nullID(request.ProfileID), now, now)
}

// GetJob returns one job.
func (s *Store) GetJob(ctx context.Context, id int64) (Job, error) {
	job, err := getJob(ctx, s.db, id)
	if err != nil {
		return job, fmt.Errorf("reading job %d: %w", id, err)
	}
	return job, nil
}

func getJob(ctx context.Context, q querier, id int64) (Job, error) {
	return scanJob(q.QueryRowContext(ctx, "SELECT "+jobColumns+" FROM job WHERE id = ?", id))
}

// OpenJob returns an item's unfinished job, or ErrNotFound.
func (s *Store) OpenJob(ctx context.Context, itemID int64) (Job, error) {
	job, err := openJob(ctx, s.db, itemID)
	if err != nil {
		return job, fmt.Errorf("looking for a job of item %d: %w", itemID, err)
	}
	return job, nil
}

func openJob(ctx context.Context, q querier, itemID int64) (Job, error) {
	return scanJob(q.QueryRowContext(ctx, "SELECT "+jobColumns+` FROM job
		WHERE item_id = ? AND state IN ('queued', 'running', 'waiting', 'needs_user')`, itemID))
}

// ListJobs returns the latest jobs in any of the given states, newest first. No states means all.
func (s *Store) ListJobs(ctx context.Context, limit int, states ...model.JobState) ([]Job, error) {
	where, args := "1 = 1", []any{}
	if len(states) > 0 {
		where = "state IN (" + placeholders(len(states)) + ")"
		for _, state := range states {
			args = append(args, state)
		}
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+jobColumns+" FROM job WHERE "+where+" ORDER BY id DESC LIMIT ?", append(args, limit)...)
	jobs, err := collect(rows, err, scanJob)
	if err != nil {
		return nil, fmt.Errorf("listing jobs: %w", err)
	}
	return jobs, nil
}

// isNoted is SQL for Job.IsNoted.
const isNoted = `(job.kind = 'download' AND job.state = 'needs_user' AND job.error_class = 'members_only' AND job.priority < 0
	AND EXISTS (SELECT 1 FROM item JOIN show ON show.id = item.show_id WHERE item.id = job.item_id AND show.subscribed = 1))`

// NextJobs returns jobs in any of the given states, in the order they will run, without those that are
// only noted.
func (s *Store) NextJobs(ctx context.Context, limit int, states ...model.JobState) ([]Job, error) {
	args := []any{}
	for _, state := range states {
		args = append(args, state)
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+jobColumns+" FROM job WHERE state IN ("+placeholders(len(states))+
		") AND NOT "+isNoted+" ORDER BY "+inTurn+" LIMIT ?", append(args, limit)...)
	jobs, err := collect(rows, err, scanJob)
	if err != nil {
		return nil, fmt.Errorf("listing the next jobs: %w", err)
	}
	return jobs, nil
}

// CountJobs says how many jobs are in a state.
func (s *Store) CountJobs(ctx context.Context, state model.JobState) (int, error) {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM job WHERE state = ?", state).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting jobs: %w", err)
	}
	return count, nil
}

// Queued counts jobs that wait together.
type Queued struct {
	LibraryID int64
	Site      string
	IsHeld    bool // until someone signs in at Site
	Count     int
}

// CountWaiting counts the jobs that have still to run, by library, site and whether they are held.
func (s *Store) CountWaiting(ctx context.Context) ([]Queued, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT COALESCE(item.library_id, 0), job.site, `+isHeld+` AS held, COUNT(*)
		FROM job JOIN item ON item.id = job.item_id WHERE job.state IN ('queued', 'waiting')
		GROUP BY item.library_id, job.site, held ORDER BY job.site, item.library_id`)
	counts, err := collect(rows, err, func(row scanner) (one Queued, err error) {
		err = row.Scan(&one.LibraryID, &one.Site, &one.IsHeld, &one.Count)
		return one, err
	})
	if err != nil {
		return nil, fmt.Errorf("counting what waits: %w", err)
	}
	return counts, nil
}

// ---- Running ----

// Skip names jobs that must not start now.
type Skip struct {
	RecordingsOnly bool
	Sites          []string
	Libraries      []int64 // such as those whose disk is not there
	// Searches are sites where no search for subtitles that is one of many may start.
	Searches []string
}

// isHeld is SQL for a job of a show that waits for a person to sign in. One that a person pasted is not
// held.
const isHeld = `(job.priority < 0 AND EXISTS (SELECT 1 FROM item JOIN show ON show.id = item.show_id
	WHERE item.id = job.item_id AND show.login_site = job.site))`

// RecordingSlot returns the job that is capturing or waiting to resume.
// A site pause may outlast the recording, so test Until independently
// of when the site may next be asked.
func (s *Store) RecordingSlot(ctx context.Context) (int64, error) {
	return recordingSlot(ctx, s.db, s.now())
}

func recordingSlot(ctx context.Context, q querier, now time.Time) (int64, error) {
	var id int64
	err := q.QueryRowContext(ctx, `SELECT job.id FROM job JOIN item ON item.id=job.item_id
		WHERE job.site = ? AND job.state IN ('running', 'queued', 'waiting')
			AND (job.state = 'running' OR (json_extract(media_json,'$.Recording.HasParts')
				AND NOT json_extract(media_json,'$.Recording.Finish')
				AND unixepoch(json_extract(media_json,'$.Recording.Until'),'subsec') * 1000 > ?))
		ORDER BY job.state = 'running' DESC, job.id LIMIT 1`, RecordingSite, now.UnixMilli()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// ClaimJob takes the next job that may run: the first inTurn, whose time has come, whose
// site has nothing running and is not paused, also not for its kind, and that is neither held nor in skip. It first returns
// expired leases to the queue. It returns ErrNoJob when there is nothing to do.
func (s *Store) ClaimJob(ctx context.Context, lease time.Duration, ytdlpVersion string, skip Skip) (Job, error) {
	var job Job
	found := false
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		if _, err := recoverJobs(ctx, tx, now); err != nil {
			return err
		}
		var id int64
		args := []any{now.UnixMilli(), RecordingSite, skip.RecordingsOnly, now.UnixMilli(), now.UnixMilli()}
		for _, site := range skip.Sites {
			args = append(args, site)
		}
		args = append(args, PriorityBackfill)
		for _, site := range skip.Searches {
			args = append(args, site)
		}
		for _, library := range skip.Libraries {
			args = append(args, library)
		}
		slot := ""
		if skip.RecordingsOnly {
			owner, err := recordingSlot(ctx, tx, now)
			if err != nil {
				return err
			}
			if owner != 0 {
				slot = " AND id = ? "
				args = append(args, owner)
			}
		}
		err := tx.QueryRowContext(ctx, `SELECT id FROM job
			WHERE state IN ('queued', 'waiting') AND run_after <= ? AND (site = ?) = ?
				AND site NOT IN (SELECT site FROM job WHERE state = 'running')
				AND `+pauseKey+` NOT IN (SELECT site FROM site_pause WHERE until > ?)
				AND NOT (kind = 'subtitles' AND site IN (SELECT site FROM subtitles_pause WHERE until > ?))
				AND site NOT IN (`+placeholders(len(skip.Sites))+`)
				AND NOT (kind = 'subtitles' AND priority <= ? AND site IN (`+placeholders(len(skip.Searches))+`))
				AND NOT EXISTS (SELECT 1 FROM item WHERE item.id = job.item_id AND library_id IN (`+placeholders(len(skip.Libraries))+`))
				AND NOT `+isHeld+slot+`
			ORDER BY `+inTurn+` LIMIT 1`, args...).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil // commit, to keep any recovery
		}
		if err != nil {
			return err
		}
		found = true
		if err := execOne(ctx, tx, `UPDATE job SET state = 'running', lease_token = ?, lease_until = ?, ytdlp_version = ?, updated_at = ?
			WHERE id = ?`, rand.Text(), now.Add(lease).UnixMilli(), ytdlpVersion, now.UnixMilli(), id); err != nil {
			return err
		}
		job, err = getJob(ctx, tx, id)
		return err
	})
	if err != nil {
		return job, fmt.Errorf("claiming a job: %w", err)
	}
	if !found {
		return job, ErrNoJob
	}
	return job, nil
}

// RecoverJobs returns jobs whose lease ran out to the queue and says how many there were. ClaimJob
// does this too; call it at start so the interface is right at once.
func (s *Store) RecoverJobs(ctx context.Context) (int, error) {
	var count int
	err := s.inTx(ctx, func(tx *sql.Tx) (err error) {
		count, err = recoverJobs(ctx, tx, s.now())
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("recovering jobs: %w", err)
	}
	return count, nil
}

// TakeOverJobs is RecoverJobs without waiting for leases to run out. Call it only at start, while
// holding whatever guarantees that no other dlish uses this database.
func (s *Store) TakeOverJobs(ctx context.Context) (int, error) {
	if _, err := s.db.ExecContext(ctx, "UPDATE job SET lease_until = 0 WHERE state = 'running'"); err != nil {
		return 0, fmt.Errorf("taking over jobs: %w", err)
	}
	return s.RecoverJobs(ctx)
}

// ReturnJob puts a running job back in the queue as if it had not been claimed, such as for a
// pause or a shutdown. It is not an attempt.
func (s *Store) ReturnJob(ctx context.Context, job Job) error {
	if err := s.changeLeased(ctx, s.db, job, "state = 'queued', lease_token = NULL, lease_until = NULL"); err != nil {
		return fmt.Errorf("returning job %d to the queue: %w", job.ID, err)
	}
	return nil
}

// SetJobVersion records that a running job uses another yt-dlp than the one it was claimed with.
func (s *Store) SetJobVersion(ctx context.Context, job Job, ytdlpVersion string) error {
	if err := s.changeLeased(ctx, s.db, job, "ytdlp_version = ?", ytdlpVersion); err != nil {
		return fmt.Errorf("recording the yt-dlp version of job %d: %w", job.ID, err)
	}
	return nil
}

// recoverJobs counts the lost run as an attempt, so a download that crashes dlish every time
// stops being retried by whoever reads Attempt.
func recoverJobs(ctx context.Context, tx *sql.Tx, now time.Time) (int, error) {
	result, err := tx.ExecContext(ctx, `UPDATE job SET state = 'queued', attempt = attempt + (site <> ?), lease_token = NULL, lease_until = NULL,
		updated_at = ? WHERE state = 'running' AND lease_until <= ?`, RecordingSite, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	return int(count), err
}

// RenewLease extends a running job's lease. ErrLeaseLost means stop working on it.
func (s *Store) RenewLease(ctx context.Context, job *Job, lease time.Duration) error {
	until := s.now().Add(lease)
	if err := s.changeLeased(ctx, s.db, *job, "lease_until = ?", until.UnixMilli()); err != nil {
		return fmt.Errorf("renewing job %d: %w", job.ID, err)
	}
	job.LeaseUntil = time.UnixMilli(until.UnixMilli()).UTC()
	return nil
}

// Failure is why a job stopped and when to try again.
type Failure struct {
	Class  model.ErrorClass
	Text   string // a sentence for a person
	Detail string // yt-dlp's own words
	// RunAfter is the next try. Zero means a person must decide first.
	RunAfter time.Time
	// KeepAttempts leaves the attempt count alone, for waits that are nobody's failure: a disk that is
	// away, or a stream that has not started.
	KeepAttempts  bool
	ResetAttempts bool
	// IsRefusal counts it among Job.Refusals, and IsOwn among Job.OwnRefusals.
	IsRefusal, IsOwn bool
}

// afresh is SQL that makes a job forget how it went so far.
const afresh = `state = 'queued', attempt = 0, refusals = 0, own_refusals = 0, refused_at = NULL,
	error_class = '', error_text = '', error_detail = ''`

// AnsweredOthers reports whether a job's site has served another one since it last refused this one, so that
// refusing it again is about this video and not about dlish. A site may still answer searches for subtitles while it
// refuses downloads, so for a download only other downloads count.
func (s *Store) AnsweredOthers(ctx context.Context, job Job) (answered bool, err error) {
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM job
		WHERE site = ? AND id <> ? AND state = 'done' AND updated_at > ? AND (kind = 'download' OR ? = 'subtitles'))`,
		job.Site, job.ID, job.refusedAt, job.Kind).Scan(&answered); err != nil {
		return false, fmt.Errorf("looking for what %s answered: %w", job.Site, err)
	}
	return answered, nil
}

// FailJob ends a run without success. The job waits for its next try or for a person.
func (s *Store) FailJob(ctx context.Context, job Job, failure Failure) error {
	state, runAfter := model.JobWaiting, failure.RunAfter
	if runAfter.IsZero() {
		state, runAfter = model.JobNeedsUser, job.RunAfter
	}
	counted := 1
	if failure.KeepAttempts {
		counted = 0
	}
	if failure.ResetAttempts {
		counted = -job.Attempt
	}
	refusedAt := job.refusedAt
	if failure.IsRefusal {
		refusedAt = sql.NullInt64{Int64: s.now().UnixMilli(), Valid: true}
	}
	if err := s.changeLeased(ctx, s.db, job, `state = ?, run_after = ?, attempt = attempt + ?, refusals = refusals + ?,
		own_refusals = own_refusals + ?, refused_at = ?, error_class = ?, error_text = ?, error_detail = ?,
		lease_token = NULL, lease_until = NULL`, state, runAfter.UnixMilli(), counted, failure.IsRefusal,
		failure.IsOwn, refusedAt, failure.Class, failure.Text, failure.Detail); err != nil {
		return fmt.Errorf("recording failure of job %d: %w", job.ID, err)
	}
	return nil
}

// CompleteJob records that a job's video is filed: its files, the item, the job and the end of the
// filing journal, all at once. files belong to the video. ofShow are those that the job wrote for the whole
// show: a deleted video leaves them, a deleted show takes them along.
func (s *Store) CompleteJob(ctx context.Context, job Job, libraryID int64, files []File, ofShow ...File) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.changeLeased(ctx, tx, job, `state = 'done', error_class = '', error_text = '', error_detail = '',
			lease_token = NULL, lease_until = NULL`); err != nil {
			return err
		}
		if err := replaceFiles(ctx, tx, job.ItemID, files); err != nil {
			return err
		}
		if err := keepShowFiles(ctx, tx, job.ItemID, ofShow); err != nil {
			return err
		}
		if err := execOne(ctx, tx, "UPDATE item SET state = 'have', library_id = ?, arrived_at = ?, updated_at = ? WHERE id = ?",
			libraryID, s.now().UnixMilli(), s.now().UnixMilli(), job.ItemID); err != nil {
			return err
		}
		// Its last word is no longer a refusal: see inTurn.
		if _, err := tx.ExecContext(ctx, "DELETE FROM site_pause WHERE site = ? AND until <= ?", job.Site, s.now().UnixMilli()); err != nil {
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

// changeLeased updates a job only while the caller's lease holds. set is SQL from this file.
func (s *Store) changeLeased(ctx context.Context, q querier, job Job, set string, args ...any) error {
	args = append(args, s.now().UnixMilli(), job.ID, job.leaseToken)
	err := execOne(ctx, q, "UPDATE job SET "+set+", updated_at = ? WHERE id = ? AND state = 'running' AND lease_token = ?", args...)
	if errors.Is(err, ErrNotFound) {
		return ErrLeaseLost
	}
	return err
}

// ---- What a person can do ----

// CancelJob stops an open job. A running worker finds out from RenewLease. Cancelling a finished
// job returns ErrNotFound.
//
// Once filing has begun it returns ErrFiling, unless filing itself failed and waits for a person.
// Then the journal is dropped; call filing.Undo first, while it can still say what was moved. A search for subtitles
// can be cancelled like that whenever it does not run, because the video itself is not on its way.
func (s *Store) CancelJob(ctx context.Context, id int64) error {
	if err := s.inTx(ctx, func(tx *sql.Tx) error { return s.cancelJob(ctx, tx, id) }); err != nil {
		return fmt.Errorf("cancelling job %d: %w", id, err)
	}
	return nil
}

func (s *Store) cancelJob(ctx context.Context, tx *sql.Tx, id int64) error {
	var filing bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM filing_journal JOIN job ON job.id = job_id WHERE job_id = ? AND state <> 'needs_user'
				AND (kind = 'download' OR state = 'running'))`, id).Scan(&filing); err != nil {
		return err
	}
	if filing {
		return ErrFiling
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM filing_journal WHERE job_id = ?", id); err != nil {
		return err
	}
	return execOne(ctx, tx, `UPDATE job SET state = 'cancelled', error_class = ?, lease_token = NULL, lease_until = NULL, updated_at = ?
		WHERE id = ? AND state IN `+openJobs, model.ErrCancelled, s.now().UnixMilli(), id)
}

// MoveUp puts a show's unfinished download among the pasted ones and lifts its date limit, because a
// person asked for this very video. One that waits for another try, or had stopped, starts afresh. A
// pause of its site stays, as many downloads depend on it. It returns ErrNotFound if the item has no
// job that waits behind.
func (s *Store) MoveUp(ctx context.Context, itemID int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		job, err := openJob(ctx, tx, itemID)
		if err != nil {
			return err
		}
		if job.Priority >= PriorityPasted || job.Kind != JobDownload {
			return ErrNotFound
		}
		now := s.now().UnixMilli()
		if err := execOne(ctx, tx, "UPDATE item SET not_before = NULL, asked = 1, updated_at = ? WHERE id = ?", now, itemID); err != nil {
			return err
		}
		if err := execOne(ctx, tx, "UPDATE job SET priority = ?, updated_at = ? WHERE id = ?", PriorityPasted, now, job.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE job SET "+afresh+`, run_after = ? WHERE id = ? AND state IN ('waiting', 'needs_user')`, now, job.ID)
		return err
	})
	if err != nil {
		return fmt.Errorf("moving up item %d: %w", itemID, err)
	}
	return nil
}

// The single recording slot is independent of a site's request limit.
// Local joins need no access to the site.
const pauseKey = `CASE WHEN job.site = '` + RecordingSite + `' THEN
 (SELECT CASE WHEN json_extract(media_json,'$.Recording.Finish') THEN ''
 ELSE coalesce(json_extract(media_json,'$.Recording.Site'),json_extract(media_json,'$.Site')) END
 FROM item WHERE id = job.item_id) ELSE job.site END`

// RetryJob runs a waiting or stopped job as soon as possible, with its attempts and last error
// forgotten. Someone asked for it, so it also ends a pause of the job's site, and for a search for
// subtitles what holds those back.
func (s *Store) RetryJob(ctx context.Context, id int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now().UnixMilli()
		if err := execOne(ctx, tx, "UPDATE job SET "+afresh+`, run_after = ?, updated_at = ?
			WHERE id = ? AND state IN ('queued', 'waiting', 'needs_user')`, now, now, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM site_pause WHERE site = (SELECT "+pauseKey+" FROM job WHERE id = ?)", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM subtitles_pause
			WHERE site = (SELECT site FROM job WHERE id = ? AND kind = 'subtitles')`, id)
		return err
	})
	if err != nil {
		return fmt.Errorf("retrying job %d: %w", id, err)
	}
	return nil
}

// ---- Waiting together ----

// PauseSite keeps every job of a site from starting before a time. From then on downloads go before searches for
// subtitles, until one of those is answered.
func (s *Store) PauseSite(ctx context.Context, site string, until time.Time) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO site_pause (site, until) VALUES (?, ?)
			ON CONFLICT (site) DO UPDATE SET until = max(until, excluded.until)`, site, until.UnixMilli()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO subtitles_pause (site, until, goes_last) VALUES (?, 0, 1)
			ON CONFLICT (site) DO UPDATE SET goes_last = 1`, site)
		return err
	})
	if err != nil {
		return fmt.Errorf("pausing %s: %w", site, err)
	}
	return nil
}

// PauseSubtitles keeps only a site's searches for subtitles from starting before a time.
func (s *Store) PauseSubtitles(ctx context.Context, site string, until time.Time) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO subtitles_pause (site, until, goes_last) VALUES (?, ?, 0)
		ON CONFLICT (site) DO UPDATE SET until = max(until, excluded.until)`, site, until.UnixMilli()); err != nil {
		return fmt.Errorf("pausing subtitles from %s: %w", site, err)
	}
	return nil
}

// SitePauses returns the sites paused now and until when.
func (s *Store) SitePauses(ctx context.Context) (map[string]time.Time, error) {
	return s.pauses(ctx, "site_pause")
}

// SubtitlePauses returns the sites where only searches for subtitles are paused now, and until when.
func (s *Store) SubtitlePauses(ctx context.Context) (map[string]time.Time, error) {
	return s.pauses(ctx, "subtitles_pause")
}

// pauses reads one of the two tables of pauses.
func (s *Store) pauses(ctx context.Context, table string) (map[string]time.Time, error) {
	type pause struct {
		site  string
		until sql.NullInt64
	}
	rows, err := s.db.QueryContext(ctx, "SELECT site, until FROM "+table+" WHERE until > ?", s.now().UnixMilli())
	pauses, err := collect(rows, err, func(row scanner) (found pause, err error) {
		err = row.Scan(&found.site, &found.until)
		return found, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading site pauses: %w", err)
	}
	bySite := make(map[string]time.Time, len(pauses))
	for _, pause := range pauses {
		bySite[pause.site] = fromMillis(pause.until)
	}
	return bySite, nil
}

// HurryJobs brings the next try of every job waiting because of class forward to now, and returns
// the items concerned.
func (s *Store) HurryJobs(ctx context.Context, class model.ErrorClass) ([]int64, error) {
	now := s.now().UnixMilli()
	rows, err := s.db.QueryContext(ctx, `UPDATE job SET run_after = ?, updated_at = ?
		WHERE state = 'waiting' AND error_class = ? AND run_after > ? RETURNING item_id`, now, now, class, now)
	items, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("hurrying jobs: %w", err)
	}
	return items, nil
}

// ---- Filing journal ----

// FilingJournal is one job's filing progress. It implements filing.Journal. After a crash the job
// returns to the queue with its journal, and whoever claims it next continues.
type FilingJournal struct {
	store *Store
	job   Job
}

// FilingJournal returns the journal for a job the caller has claimed.
func (s *Store) FilingJournal(job Job) *FilingJournal { return &FilingJournal{store: s, job: job} }

// Load returns the saved entry, or nil if filing has not begun.
func (j *FilingJournal) Load(ctx context.Context) ([]byte, error) {
	var entry []byte
	err := j.store.db.QueryRowContext(ctx, "SELECT entry FROM filing_journal WHERE job_id = ?", j.job.ID).Scan(&entry)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return entry, err
}

// Save replaces the entry. It returns ErrLeaseLost, and saves nothing, unless the caller still
// holds the job. That is what stops two workers from filing one download.
func (j *FilingJournal) Save(ctx context.Context, entry []byte) error {
	err := execOne(ctx, j.store.db, `INSERT INTO filing_journal (job_id, entry, updated_at)
		SELECT id, ?, ? FROM job WHERE id = ? AND state = 'running' AND lease_token = ?
		ON CONFLICT (job_id) DO UPDATE SET entry = excluded.entry, updated_at = excluded.updated_at`,
		entry, j.store.now().UnixMilli(), j.job.ID, j.job.leaseToken)
	if errors.Is(err, ErrNotFound) {
		return ErrLeaseLost
	}
	return err
}
