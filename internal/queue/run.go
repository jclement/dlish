// One job, from claim to a filed video or a recorded failure.
package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// progressEvery limits how often progress is announced. yt-dlp reports twice as often.
const progressEvery = time.Second

// run is one job at work.
type run struct {
	retryLive, grew bool
	stopped         chan struct{}
	capture         context.Context
	stopCapture     context.CancelFunc
	job             store.Job
	ctx             context.Context // ends early on pause, shutdown, cancel or a lost lease; the cause says which
	cancel          context.CancelCauseFunc
	meter           meter

	item    store.Item
	version string // yt-dlp used; empty if none ran
	// secondOpinion is set when the previous yt-dlp ran, because the current one failed on this video.
	secondOpinion bool
	// noSubtitles are the languages that the site turned out to have none in, although it has others.
	noSubtitles []string
}

func (q *Queue) work(r *run) {
	defer r.cancel(nil)
	// Not the run's context: files on their way into a library need the lease after a pause too.
	renewing, stopRenewing := context.WithCancel(context.Background())
	renewed := make(chan struct{})
	go func() { defer close(renewed); q.keepLease(renewing, r) }()
	q.Changes.Item(r.job.ItemID)

	err := q.process(r)
	if r.stopped != nil {
		close(r.stopped)
	}
	stopRenewing()
	<-renewed
	// Someone who cancels meanwhile finds the job either running or settled, never between the two.
	q.control.Lock()
	defer q.control.Unlock()
	// Recording the result must not fail because dlish is stopping.
	ctx, cancel := context.WithTimeout(context.Background(), recordLimit)
	defer cancel()
	q.record(ctx, r, err)
	q.finish(r)
}

func (q *Queue) keepLease(ctx context.Context, r *run) {
	job := r.job // a copy, as RenewLease changes it
	ticker := time.NewTicker(lease / 4)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		switch err := q.Store.RenewLease(ctx, &job, lease); {
		case errors.Is(err, store.ErrLeaseLost):
			r.cancel(store.ErrLeaseLost)
			return
		case err != nil && ctx.Err() == nil:
			slog.Warn("renewing the lease of a download", "job", job.ID, "error", err)
		}
	}
}

// ---- Doing it ----

// process returns nil once the job is recorded as complete.
func (q *Queue) process(r *run) (err error) {
	if r.item, err = q.Store.GetItem(r.ctx, r.job.ItemID); err != nil {
		return err
	}
	if r.capture == nil && r.job.Attempt >= maxAttempts {
		return errGaveUp
	}
	library, err := q.library(r.ctx, r.item)
	if err != nil {
		return err
	}
	begun, err := q.Store.FilingJournal(r.job).Load(r.ctx)
	if err != nil {
		return err
	}
	if r.job.Kind == store.JobSubtitles {
		return q.subtitles(r, library, begun != nil)
	}
	if begun == nil {
		download := q.download
		if r.capture != nil {
			download = q.recordStream
		}
		if err := download(r, library); err != nil {
			return err
		}
		q.crashAt("downloaded")
	}
	return q.file(r, library)
}

func (q *Queue) download(r *run, library model.Library) error {
	if err := filing.CheckLibrary(library.Path); err != nil {
		return err
	}
	runner, release := q.runnerFor(r)
	defer release()
	if err := q.Store.SetJobVersion(r.ctx, r.job, r.version); err != nil {
		return err
	}
	if err := q.readDetails(r, runner); err != nil {
		return q.membersOnly(r, err)
	}
	profile, err := q.profile(r.ctx, r.job.ProfileID, library)
	if err != nil {
		return err
	}
	dir, err := filing.PrepareStaging(library, r.job.ID, r.item.Media)
	if err != nil {
		return err
	}
	r.meter.begin(profile.AudioOnly)
	announced := time.Time{}
	onProgress := func(update model.Progress) {
		r.meter.update(update)
		q.crashAt("downloading")
		if now := time.Now(); now.Sub(announced) >= progressEvery {
			announced = now
			q.Changes.Item(r.job.ItemID)
		}
	}
	request := ytdlp.Request{URL: r.item.Media.URL, Dir: dir, Profile: profile}
	result, err := withCookies(r.ctx, q, r.item.Media.URL, func(cookies string) (ytdlp.Result, error) {
		request.Cookies = cookies
		return runner.Download(r.ctx, request, onProgress)
	})
	if err != nil {
		return q.membersOnly(r, err)
	}
	if err := removeLeftovers(dir, result); err != nil {
		return err
	}
	q.addArtwork(r, library, dir)
	return nil
}

// runnerFor chooses the yt-dlp for a run: the current one, or the one before it if the current one
// already failed on this video. See trial, which is about downloads only.
func (q *Queue) runnerFor(r *run) (ytdlp.Runner, func()) {
	bin, release := q.Versions.Use()
	if r.capture == nil && r.job.Kind == store.JobDownload && q.trial.wantsSecondOpinion(bin.Version, r.item.ID) {
		if previous, releasePrevious, ok := q.Versions.UsePrevious(); ok {
			release()
			bin, release, r.secondOpinion = previous, releasePrevious, true
		}
	}
	r.version = bin.Version
	runner := q.Runner
	runner.Bin = bin.Path
	return runner, release
}

// profile returns the quality for one download, else the library's.
func (q *Queue) profile(ctx context.Context, chosen int64, library model.Library) (model.Profile, error) {
	if chosen == 0 {
		chosen = library.ProfileID
	}
	return q.Store.GetProfile(ctx, chosen)
}

// removeLeftovers deletes what an interrupted conversion left beside the result. Filing would
// otherwise find two media files and not know which one is meant.
func removeLeftovers(dir string, result ytdlp.Result) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("listing the download folder: %w", err)
	}
	for _, entry := range entries {
		name := filepath.Join(dir, entry.Name())
		wanted := slices.ContainsFunc(result.Files, func(file ytdlp.File) bool { return file.Path == name })
		if !wanted && entry.Type().IsRegular() {
			if err := os.Remove(name); err != nil {
				return fmt.Errorf("clearing the download folder: %w", err)
			}
		}
	}
	return nil
}

// ---- Filing ----

// file moves the download into the library and records it. From here on a pause or shutdown waits,
// because finishing takes moments and stopping halfway helps nobody.
func (q *Queue) file(r *run, library model.Library) error {
	ctx := context.WithoutCancel(r.ctx)
	q.shelves.RLock()
	defer q.shelves.RUnlock()
	r.meter.stage(StageFile)
	q.Changes.Item(r.job.ItemID)
	request, err := q.reserve(ctx, r.item, library)
	if err != nil {
		return err
	}
	journal := q.noteFolders(ctx, library, watchedJournal{Journal: q.Store.FilingJournal(r.job), saved: func() { q.crashAt("journal") }})
	result, err := filing.Apply(ctx, r.job.ID, request, journal)
	var already *filing.AlreadyFiledError
	if errors.As(err, &already) {
		if r.capture != nil {
			return filing.ErrCollision
		}
		// The library has this very video, perhaps from before the database was lost. Keep that one.
		if err := q.complete(ctx, r, library, already.Files); err != nil {
			return err
		}
		q.discard(ctx, r.job)
		return nil
	}
	if err != nil {
		return err
	}
	q.crashAt("filed")
	if err := q.complete(ctx, r, library, result.Files); err != nil {
		return err
	}
	q.crashAt("completed")
	return nil
}

func (q *Queue) complete(ctx context.Context, r *run, library model.Library, filed []filing.File) error {
	var files, ofShow []store.File
	for _, file := range filed {
		record := store.File{LibraryID: library.ID, Path: file.Path, Kind: string(file.Kind),
			Size: file.Size, ProfileID: cmp.Or(r.job.ProfileID, library.ProfileID), Found: file.Found, ModifiedAt: file.ModifiedAt}
		if !file.Shared {
			if record.Found && q.knownByAnotherName(ctx, r.job.ItemID, record) {
				record.Found = false
			}
			files = append(files, record)
		} else if !file.Found { // one that was there may be a person's own, and is on record if it is not
			ofShow = append(ofShow, record)
		}
	}
	beside, err := q.subtitlesBeside(ctx, r.job.ItemID, library, files)
	if err != nil {
		return err
	}
	return q.Store.CompleteJob(ctx, r.job, library.ID, append(files, beside...), ofShow...)
}

// A second library can lead to the very same file. If either disk cannot tell us, leave it alone.
func (q *Queue) knownByAnotherName(ctx context.Context, itemID int64, file store.File) bool {
	others, err := q.Store.OtherNames(ctx, itemID, file)
	if err != nil || len(others) == 0 {
		return false
	}
	places, err := q.placesOf(ctx, append(others, file), q.troubledLibraries())
	if err != nil {
		return false
	}
	last := len(places) - 1
	same, err := q.sameFile.IsAny(places[last], places[:last])
	return err == nil && same
}

// subtitlesBeside returns the subtitles on record that lie beside a new copy under its name and did not come with it,
// as those that someone asked for later. They fit it, so they stay its files.
func (q *Queue) subtitlesBeside(ctx context.Context, itemID int64, library model.Library, files []store.File) (beside []store.File, err error) {
	video := slices.IndexFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileMedia) })
	if video < 0 {
		return nil, nil
	}
	prefix := strings.TrimSuffix(files[video].Path, path.Ext(files[video].Path)) + "."
	recorded, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return nil, err
	}
	for _, file := range recorded {
		if file.Kind != string(filing.FileSubtitle) || file.LibraryID != library.ID || !strings.HasPrefix(file.Path, prefix) ||
			slices.ContainsFunc(files, func(other store.File) bool { return other.Path == file.Path }) {
			continue
		}
		if isThere, err := filing.IsThere(filing.Place{Library: library, Path: file.Path}); err != nil {
			return nil, err
		} else if isThere {
			file.Found = file.Found || file.IsUnsure
			beside = append(beside, file)
		}
	}
	return beside, nil
}

// watchedJournal calls saved after each entry.
type watchedJournal struct {
	filing.Journal
	saved func()
}

func (j watchedJournal) Save(ctx context.Context, entry []byte) error {
	err := j.Journal.Save(ctx, entry)
	j.saved()
	return err
}

// undoFiling takes back a filing that failed part way. The caller holds control and has checked that
// no worker has the job.
func (q *Queue) undoFiling(ctx context.Context, job store.Job) error {
	journal := q.Store.FilingJournal(job)
	if begun, err := journal.Load(ctx); err != nil || begun == nil {
		return err
	}
	item, err := q.Store.GetItem(ctx, job.ItemID)
	if err != nil {
		return err
	}
	library, err := q.library(ctx, item)
	if err != nil {
		return err
	}
	return filing.Undo(ctx, library, journal)
}

// discard deletes a job's staging folder. A failure only wastes space, so it is logged.
func (q *Queue) discard(ctx context.Context, job store.Job) {
	item, err := q.Store.GetItem(ctx, job.ItemID)
	if err == nil {
		var library model.Library
		if library, err = q.library(ctx, item); err == nil {
			err = filing.DiscardStaging(library, job.ID, item.Media)
		}
	}
	if err != nil {
		slog.Warn("deleting an abandoned download", "job", job.ID, "error", err)
	}
}

// ---- Recording how it ended ----

// record settles a job. The caller holds control.
func (q *Queue) record(ctx context.Context, r *run, err error) {
	if err == nil {
		q.succeeded(ctx, r)
		return
	}
	if errors.Is(err, errLeftOut) {
		slog.Info("left out a listed video", "title", r.item.Media.Title, "site", r.job.Site)
		q.Changes.Reload()
		return
	}
	switch cause := context.Cause(r.ctx); {
	case errors.Is(cause, errCancelled):
		q.discard(ctx, r.job)
		return
	case errors.Is(cause, store.ErrLeaseLost), errors.Is(err, store.ErrLeaseLost):
		// A cancel can show itself this way first.
		if job, err := q.Store.GetJob(ctx, r.job.ID); err == nil && job.State == model.JobCancelled {
			q.discard(ctx, r.job)
			return
		}
		slog.Warn("a download was taken over by another worker", "job", r.job.ID)
		return
	case errors.Is(cause, errPaused), errors.Is(cause, errStopping):
		if r.capture != nil {
			if job, e := q.Store.GetJob(ctx, r.job.ID); e == nil && job.State == model.JobCancelled {
				return
			}
		}
		// A refusal that came before the stop still sets the next turn, even after a restart.
		if failure := explain(err); failure.class == model.ErrRateLimited {
			q.fail(ctx, r, failure)
			return
		}
		if err := q.Store.ReturnJob(ctx, r.job); err != nil {
			slog.Error("returning a download to the queue", "error", err)
		}
		return
	}
	if r.job.Kind == store.JobSubtitles && q.dropIfGone(ctx, r) {
		return
	}
	q.fail(ctx, r, explain(err))
}

func (q *Queue) succeeded(ctx context.Context, r *run) {
	delete(q.refusals, refuser{r.item.ShowID, r.job.Site, r.job.Kind})
	if r.job.Kind == store.JobSubtitles {
		return // it says nothing about whether this yt-dlp can download
	}
	slog.Info("filed", "title", r.item.Media.Title, "site", r.job.Site)
	if r.item.ShowID != 0 || q.hasOld(ctx, r.item.ID) {
		q.Tidy() // it may have taken the place of an older one, or of a deleted copy of itself
	}
	if r.version == "" || r.capture != nil {
		return // filing only
	}
	if bad, reason := q.trial.succeeded(ctx, r.version, r.job.Site, r.item.ID, r.secondOpinion); bad != "" {
		q.rollBack(ctx, bad, reason)
	}
}

func (q *Queue) fail(ctx context.Context, r *run, failure failed) {
	if isHopeless(r.job, failure.class) {
		slog.Info("there are no subtitles to be had", "title", r.item.Media.Title, "site", r.job.Site, "reason", failure.text)
		if err := q.Store.CompleteSubtitles(ctx, r.job, nil, store.MissingSubtitles{}); err != nil {
			slog.Error("recording a search for subtitles", "error", err)
		}
		return
	}
	if failure.class == model.ErrRateLimited {
		var err error
		if failure.isOwn, err = q.Store.AnsweredOthers(ctx, r.job); err != nil {
			slog.Error("judging a refusal", "error", err)
		}
	}
	verdict := q.schedule.decide(failure, r.job, r.item, time.Now())
	if r.retryLive {
		verdict = q.schedule.liveWait(failure, r.job.Attempt, r.grew)
	}
	if failure.class == model.ErrExtractor && r.capture == nil && r.job.Kind == store.JobDownload {
		_, release, hasPrevious := q.Versions.UsePrevious()
		if hasPrevious {
			release()
		}
		q.trial.failed(ctx, r.version, r.job.Site, r.item.ID, r.secondOpinion, hasPrevious)
	}
	if verdict.freshen && !q.updateIsDue(ctx) {
		verdict.freshen = false
		verdict.RunAfter = time.Now().Add(q.schedule.soon)
	}
	if verdict.holdForDisk && !q.holdFor(ctx, r.item) {
		// The library has room, so another disk is full. Nothing here can tell when that ends.
		verdict.KeepAttempts = false
		if r.job.Attempt+1 >= maxAttempts {
			verdict.RunAfter = time.Time{}
		}
	}
	if !verdict.pauseSite.IsZero() {
		site := r.job.Site
		if r.capture != nil {
			site = siteKey(r.item.Media.Site)
		}
		if err := q.Store.PauseSite(ctx, site, verdict.pauseSite); err != nil {
			slog.Error("pausing a site", "error", err)
		}
	}
	if !verdict.pauseSubtitles.IsZero() {
		q.pauseSubtitles(ctx, r.job.Site, verdict.pauseSubtitles)
	}
	slog.Warn("download failed", "job", r.job.ID, "site", r.job.Site, "class", failure.class, "reason", failure.text)
	if err := q.Store.FailJob(ctx, r.job, verdict.Failure); err != nil {
		slog.Error("recording a failed download", "error", err)
		return
	}
	if failure.waitOnly {
		q.noteTrouble(r.item.Route.LibraryID, failure.text)
	}
	if failure.class == model.ErrNeedsLogin {
		q.countRefusal(ctx, r)
	}
	if verdict.freshen {
		q.startUpdate() // when it ends, the jobs waiting for it are hurried
	}
}

// ---- Sites that want a signed-in account ----

// refuser is a site as one show meets it with one kind of job. Each show counts for itself: age-restricted
// videos in one channel say nothing about another. Nor do old videos without subtitles about new ones.
type refuser struct {
	showID int64
	site   string
	kind   string
}

// countRefusal holds a show's other downloads once its site has refused several in a row. Asking on
// would fail thousands of times, and may get this address blocked. A pasted link was asked for by
// itself, so it does not count. Searches for subtitles hold back only searches. The caller holds control.
func (q *Queue) countRefusal(ctx context.Context, r *run) {
	if r.item.ShowID == 0 || r.job.Priority == store.PriorityPasted {
		return
	}
	by := refuser{r.item.ShowID, r.job.Site, r.job.Kind}
	q.refusals[by]++
	if q.refusals[by] < refusalsToHold {
		return
	}
	if r.job.Kind == store.JobSubtitles {
		q.pauseSubtitles(ctx, r.job.Site, time.Now().Add(q.schedule.signIn))
		return
	}
	if err := q.Store.HoldShow(ctx, r.item.ShowID, r.job.Site); err != nil {
		slog.Error("holding a show", "error", err)
		return
	}
	slog.Warn("the rest of a show waits until someone signs in", "show", r.item.ShowID, "site", r.job.Site)
	q.Changes.Shows()
}

// release ends what countRefusal did for a job's show. The caller holds control.
func (q *Queue) release(ctx context.Context, jobID int64) error {
	job, err := q.Store.GetJob(ctx, jobID)
	if err != nil {
		return err
	}
	item, err := q.Store.GetItem(ctx, job.ItemID)
	if err != nil {
		return err
	}
	delete(q.refusals, refuser{item.ShowID, job.Site, job.Kind})
	if item.ShowID == 0 {
		return nil
	}
	q.Changes.Shows()
	return q.Store.ReleaseShows(ctx, item.ShowID, job.Site)
}
