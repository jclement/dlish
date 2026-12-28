// Package queue runs downloads: it claims jobs from the store, drives yt-dlp and filing, and decides
// what a failure means. It also owns what surrounds that: looking links up, choosing where something
// is filed, keeping yt-dlp fresh, and watching library disks.
//
// The database is the truth. Everything kept only in memory here can be lost at any moment.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/feed"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/picture"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	// DefaultMaxDownloads is how many downloads run at once until someone changes it.
	DefaultMaxDownloads = 3
	// SettingMaxDownloads and SettingAutoUpdate name settings in the store.
	SettingMaxDownloads = "max_downloads"
	SettingAutoUpdate   = "auto_update"
	settingPaused       = "paused"

	lease = 2 * time.Minute
	// stopLimit is how long Run waits for work to stop. yt-dlp gets 10 seconds of it to close its
	// files; the rest lets filing finish. Containers are commonly killed after 30 seconds.
	stopLimit = 25 * time.Second
	// recordLimit bounds writing down how a run ended, which happens even during shutdown.
	recordLimit = 10 * time.Second
)

// Reasons for stopping a run. They travel as the cause of its context.
var (
	errPaused    = errors.New("downloads were paused")
	errStopping  = errors.New("dlish is stopping")
	errCancelled = errors.New("the download was cancelled")
)

// Versions is the part of updater.Updater the queue uses.
type Versions interface {
	Use() (updater.Binary, func())
	UsePrevious() (updater.Binary, func(), bool)
	Update(ctx context.Context) (updater.Binary, bool, error)
	Rollback(bad, reason string) (updater.Binary, error)
	Status() updater.Status
}

// Config is what a queue needs. Everything but Gap is required.
type Config struct {
	Store    *store.Store
	Versions Versions
	// Runner says how to run yt-dlp. Its Bin is filled in for each run.
	Runner ytdlp.Runner
	// Gap is the pause between two downloads from one site. Nil means 5 to 10 seconds.
	Gap func() time.Duration
}

// Queue runs downloads while Run does. Its other methods are safe to call at any time.
type Queue struct {
	Config
	Changes *Changes

	// control serialises claiming, pausing, retrying and cancelling, so that none of them sees a job
	// that another is halfway through changing.
	control    sync.Mutex
	refusals   map[refuser]int // how often in a row a site wanted a signed-in account, by show; needs control
	wake       chan struct{}
	wakeChecks chan struct{}
	wakeTidy   chan struct{}
	wakeDelete chan struct{}
	// shelves is held for reading while files go into a library, and for writing while some are deleted or re-filed.
	shelves  sync.RWMutex
	moveDisk filing.MoveFS
	workers  sync.WaitGroup

	mu            sync.Mutex // guards the fields below
	deletingMoves map[int64]int
	viewers       map[int64]int
	moving        map[int64]chan struct{}
	switching     map[int64]bool
	rechecking    map[int64]bool
	moveProblem   string
	runs          map[int64]*run
	siteFree      map[string]time.Time // when a site's next job may start
	// searchFree is when a site's next search for subtitles that is one of many may start.
	searchFree map[string]time.Time
	paused     bool
	hold       *diskHold
	stopping   bool
	checking   int64 // the subscription being checked, or zero
	// abandoned are cancelled jobs whose staging folders may still be there, and deleteProblem is why the deleting of
	// many videos does not go on.
	abandoned     []store.Job
	deleteProblem string

	readFeed    func(ctx context.Context, channelID string) ([]model.ListingEntry, error)
	readPicture func(ctx context.Context, link string) ([]byte, error)
	trial       trial
	updates     updates
	health      health
	sameFile    filing.SameFile
	crashAt     func(stage string) // replaced in tests, to die at a chosen moment
	space       func(string) (int64, int64, error)
	schedule    schedule
	started     time.Time
}

// New prepares a queue and reads whether it is paused. Call Run to start it.
func New(ctx context.Context, cfg Config) (*Queue, error) {
	if cfg.Gap == nil {
		cfg.Gap = func() time.Duration { return 5*time.Second + rand.N(5*time.Second) }
	}
	q := &Queue{
		Config: cfg, Changes: newChanges(), wake: make(chan struct{}, 1), wakeChecks: make(chan struct{}, 1), wakeTidy: make(chan struct{}, 1),
		wakeDelete: make(chan struct{}, 1),
		refusals:   map[refuser]int{}, runs: map[int64]*run{}, siteFree: map[string]time.Time{}, searchFree: map[string]time.Time{},
		space: filing.DiskSpace, sameFile: os.SameFile, crashAt: func(string) {}, schedule: defaultSchedule, started: time.Now(),
	}
	feeds, err := feed.New(cfg.Runner.ProxyURL)
	if err != nil {
		return nil, err
	}
	q.readFeed = feeds.Read
	pictures, err := picture.New(cfg.Runner.ProxyURL)
	if err != nil {
		return nil, err
	}
	q.readPicture = pictures.Fetch
	paused, err := cfg.Store.GetSetting(ctx, settingPaused, "false")
	if err != nil {
		return nil, err
	}
	q.paused = paused == "true"
	if err := q.trial.load(ctx, cfg.Store); err != nil {
		return nil, err
	}
	if err := q.updates.load(ctx, cfg.Store); err != nil {
		return nil, err
	}
	return q, nil
}

// Run works until ctx ends, then stops downloads so that they can be resumed and lets filing
// finish. It must be the only dlish using the database: jobs left running are taken over at once.
// An error means some work did not stop in time; the next start recovers it.
func (q *Queue) Run(ctx context.Context) error {
	lost, err := q.Store.TakeOverJobs(ctx)
	if err != nil && ctx.Err() == nil {
		return err
	}
	if lost > 0 {
		slog.Info("downloads were interrupted by a crash and will continue", "count", lost)
	}
	background, stopBackground := context.WithCancel(ctx)
	defer stopBackground()
	q.updates.start(background)
	q.workers.Go(func() { q.watchLibraries(background) })
	q.workers.Go(func() { q.updateDaily(background) })
	q.workers.Go(func() { q.checkShows(background) })
	q.workers.Go(func() { q.keepTidy(background) })
	q.workers.Go(func() { q.keepDeleting(background) })
	q.workers.Go(func() { q.keepMoving(background) })
	for ctx.Err() == nil {
		next := q.fill(ctx)
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-time.After(next):
		}
	}
	return q.stop()
}

func (q *Queue) stop() error {
	q.mu.Lock()
	q.stopping = true
	q.mu.Unlock()
	q.interrupt(errStopping)
	stopped := make(chan struct{})
	go func() { q.workers.Wait(); close(stopped) }()
	select {
	case <-stopped:
		return nil
	case <-time.After(stopLimit):
		return errors.New("some downloads did not stop in time and will be recovered at the next start")
	}
}

// Wake makes the queue look for work now.
func (q *Queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// fill starts every job that may start, and returns when to look again.
func (q *Queue) fill(ctx context.Context) time.Duration {
	q.control.Lock()
	defer q.control.Unlock()
	for ctx.Err() == nil {
		if !q.knowsLibraries() || q.isHeld(ctx) {
			return q.schedule.poll
		}
		limit := q.maxDownloads(ctx)
		busy, searched, next, running := q.busySites()
		skip := store.Skip{Sites: busy, Searches: searched, Libraries: q.troubledLibraries(), RecordingsOnly: true}
		version := q.Versions.Status().Current
		job, err := q.Store.ClaimJob(ctx, lease, version, skip)
		if errors.Is(err, store.ErrNoJob) && running < limit {
			skip.RecordingsOnly = false
			job, err = q.Store.ClaimJob(ctx, lease, version, skip)
		}
		if errors.Is(err, store.ErrNoJob) {
			return next
		}
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("looking for the next download", "error", err)
			}
			return q.schedule.poll
		}
		q.begin(job)
	}
	return q.schedule.poll
}

// begin starts a claimed job. The caller holds control.
func (q *Queue) begin(job store.Job) {
	// Not a child of Run's context: stopping goes through interrupt, which says why.
	ctx, cancel := context.WithCancelCause(context.Background())
	r := &run{job: job, ctx: ctx, cancel: cancel}
	if job.Site == store.RecordingSite {
		r.capture, r.stopCapture = context.WithCancel(ctx)
		r.stopped = make(chan struct{})
	}
	q.mu.Lock()
	q.runs[job.ID] = r
	q.mu.Unlock()
	q.workers.Go(func() { q.work(r) })
}

// finish forgets a run whose result is recorded.
func (q *Queue) finish(r *run) {
	q.mu.Lock()
	delete(q.runs, r.job.ID)
	gap := q.Gap()
	q.siteFree[r.job.Site] = time.Now().Add(gap)
	if isOneOfMany(r.job) {
		q.searchFree[r.job.Site] = time.Now().Add(time.Duration(q.schedule.searchGaps) * gap)
	}
	q.mu.Unlock()
	q.Changes.Item(r.job.ItemID)
	q.Wake()
}

// busySites lists the sites with a run or whose gap is not over, those that rest from many searches for
// subtitles, and when the first gap ends. The runs matter although the store allows one job per site: a job is
// done there a moment before its run ends and the gap begins.
func (q *Queue) busySites() (sites, searched []string, next time.Duration, running int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	next = q.schedule.poll
	for _, r := range q.runs {
		sites = append(sites, r.job.Site)
		if r.job.Site != store.RecordingSite {
			running++
		}
	}
	resting := func(gaps map[string]time.Time) (sites []string) {
		for site, free := range gaps {
			wait := time.Until(free)
			if wait <= 0 {
				delete(gaps, site)
				continue
			}
			sites, next = append(sites, site), min(next, wait)
		}
		return sites
	}
	return append(sites, resting(q.siteFree)...), resting(q.searchFree), next, running
}

func (q *Queue) isHeld(ctx context.Context) bool {
	q.mu.Lock()
	paused, hold := q.paused || q.stopping, q.hold
	q.mu.Unlock()
	if paused {
		return true
	}
	if hold == nil || !hold.isOver() {
		return hold != nil
	}
	q.liftHold()
	q.hurryJobs(ctx, model.ErrDiskFull)
	return false
}

func (q *Queue) maxDownloads(ctx context.Context) int {
	text, err := q.Store.GetSetting(ctx, SettingMaxDownloads, strconv.Itoa(DefaultMaxDownloads))
	number, parseErr := strconv.Atoi(text)
	if err != nil || parseErr != nil || number < 1 {
		return DefaultMaxDownloads
	}
	return number
}

// ---- What a person can do ----

// Paused reports whether someone paused the queue.
func (q *Queue) Paused() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.paused
}

// Pause stops running downloads, keeping what they have, and starts no more. Files being moved into
// a library are finished first.
func (q *Queue) Pause(ctx context.Context) error { return q.setPaused(ctx, true) }

// Resume undoes Pause.
func (q *Queue) Resume(ctx context.Context) error { return q.setPaused(ctx, false) }

func (q *Queue) setPaused(ctx context.Context, paused bool) error {
	q.control.Lock()
	defer q.control.Unlock()
	if err := q.Store.SetSetting(ctx, settingPaused, strconv.FormatBool(paused)); err != nil {
		return err
	}
	q.mu.Lock()
	q.paused = paused
	q.mu.Unlock()
	if paused {
		q.interrupt(errPaused)
	}
	q.Changes.Status()
	q.Wake()
	return nil
}

func (q *Queue) interrupt(why error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, r := range q.runs {
		r.cancel(why)
	}
}

// Retry runs a waiting or stuck job as soon as possible. Asking for one also lifts whatever held it
// back: its site's pause, its show waiting for someone to sign in, or a full disk.
func (q *Queue) Retry(ctx context.Context, jobID int64) error {
	q.control.Lock()
	defer q.control.Unlock()
	if err := q.Store.RetryJob(ctx, jobID); err != nil {
		return err
	}
	if err := q.release(ctx, jobID); err != nil {
		return err
	}
	q.liftHold()
	q.changed(ctx, jobID)
	q.Wake()
	return nil
}

// RetrySignIn retries every job that stopped because site wants a signed-in account, and lets the
// shows go on that wait for one. hasCookies says that cookies for the site were added, which may help
// with videos for paying members too.
func (q *Queue) RetrySignIn(ctx context.Context, site string, hasCookies bool) error {
	site = siteKey(site)
	stuck, err := q.Store.ListJobs(ctx, -1, model.JobNeedsUser)
	if err != nil {
		return err
	}
	for _, job := range stuck {
		signIn := job.ErrorClass == model.ErrNeedsLogin || hasCookies && job.ErrorClass == model.ErrMembersOnly
		if signIn && job.Site == store.RecordingSite {
			item, err := q.Store.GetItem(ctx, job.ItemID)
			if err != nil {
				return err
			}
			job.Site = siteKey(item.Media.Site)
		}
		if signIn && job.Site == site {
			if err := q.Retry(ctx, job.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
	}
	q.control.Lock()
	defer q.control.Unlock()
	maps.DeleteFunc(q.refusals, func(by refuser, _ int) bool { return by.site == site })
	if err := q.Store.ReleaseShows(ctx, 0, site); err != nil {
		return err
	}
	q.Changes.Shows()
	q.Wake()
	return nil
}

// Cancel stops a job for good and deletes what it downloaded. If filing had begun and failed, it
// takes back what this job placed in the library, and nothing else. Once the video itself is in
// the library it returns filing.ErrFiled, and while filing runs store.ErrFiling.
func (q *Queue) Cancel(ctx context.Context, jobID int64) error {
	return q.Discard(ctx, jobID, 0)
}

// Discard requires confirmation of the current amount before losing parts.
func (q *Queue) Discard(ctx context.Context, jobID, confirmed int64) error {
	q.control.Lock()
	defer q.control.Unlock()
	job, err := q.Store.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	if job.Site == store.RecordingSite {
		item, err := q.Store.GetItem(ctx, job.ItemID)
		if err != nil {
			return err
		}
		lib, err := q.library(ctx, item)
		if err != nil {
			return err
		}
		// A blocked filesystem call cannot be interrupted. Only inspect in
		// the background, never authorize a discard after the caller timed out.
		bounded, cancel := context.WithTimeout(ctx, q.schedule.discard)
		defer cancel()
		timeout := &Refusal{Text: "The recording did not stop in time. Try again."}
		check := func() error {
			type snapshot struct {
				size int64
				err  error
			}
			done := make(chan snapshot, 1)
			go func() {
				if e := filing.CheckLibrary(lib.Path); e != nil {
					done <- snapshot{err: e}
					return
				}
				n, e := RecordedBytes(lib, jobID, item.Media)
				done <- snapshot{n, e}
			}()
			var got snapshot
			select {
			case got = <-done:
			case <-bounded.Done():
				return timeout
			}
			n, err := got.size, got.err
			if err != nil {
				return err
			}
			if n != confirmed || n > 0 && job.State == model.JobRunning {
				return &Refusal{Text: "The recording has changed. Check how much is recorded before discarding it."}
			}
			return nil
		}
		if err = check(); err != nil {
			return err
		}
		if job.State == model.JobRunning {
			q.mu.Lock()
			active := q.runs[jobID]
			q.mu.Unlock()
			if active == nil {
				return store.ErrFiling
			}
			active.cancel(errPaused)
			// Check again after the last write, while fill and record are excluded.
			select {
			case <-active.stopped:
			case <-bounded.Done():
				return timeout
			}
			if err = check(); err != nil {
				return err
			}
		}
	}
	if job.State == model.JobNeedsUser || job.Kind == store.JobSubtitles && job.State != model.JobRunning {
		if err := q.undoFiling(ctx, job); err != nil {
			return err
		}
	}
	if err := q.Store.CancelJob(ctx, jobID); err != nil {
		return err
	}
	q.mu.Lock()
	r := q.runs[jobID]
	if r != nil {
		r.cancel(errCancelled) // the run discards its staging folder once yt-dlp has stopped
	}
	q.mu.Unlock()
	if r == nil || job.Site == store.RecordingSite {
		q.discard(ctx, job)
	}
	q.changed(ctx, jobID)
	return nil
}

// changed tells the interface about a job's item.
func (q *Queue) changed(ctx context.Context, jobID int64) {
	if job, err := q.Store.GetJob(ctx, jobID); err == nil {
		q.Changes.Item(job.ItemID)
	}
}

// Progress returns the live progress of a running job.
func (q *Queue) Progress(jobID int64) (Progress, bool) {
	q.mu.Lock()
	r := q.runs[jobID]
	q.mu.Unlock()
	if r == nil {
		return Progress{}, false
	}
	return r.meter.read()
}

// library reads an item's library, which it always has while a job is open.
func (q *Queue) library(ctx context.Context, item store.Item) (model.Library, error) {
	library, err := q.Store.GetLibrary(ctx, item.Route.LibraryID)
	if err != nil {
		return library, fmt.Errorf("finding the library of %q: %w", item.Media.Title, err)
	}
	return library, nil
}
