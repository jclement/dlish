// Fetching subtitles for videos that are already filed. It is a job like a download, so it waits its turn and
// heeds the site's pauses, but the video stays as it is whatever happens.
package queue

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// ---- Asking ----

// GetSubtitles queues a search for one filed video, also if an earlier one found nothing. A *Refusal explains why
// not.
func (q *Queue) GetSubtitles(ctx context.Context, itemID int64, want store.Subtitles) error {
	if err := checkSubtitles(want); err != nil {
		return err
	}
	item, err := q.Store.GetItem(ctx, itemID)
	if err != nil {
		return err
	}
	if item.State != model.ItemHave {
		return &Refusal{Known: true, Text: "dlish has no file of this video, so there is nothing to put subtitles beside."}
	}
	q.control.Lock()
	defer q.control.Unlock()
	if err := q.Store.AskSubtitles(ctx, itemID, want, siteKey(item.Media.Site)); errors.Is(err, store.ErrDoomed) {
		return &Refusal{Known: true, Text: "This video is about to be deleted. Add its link again to keep it, then ask for subtitles."}
	} else if err != nil {
		return err
	}
	q.Changes.Item(itemID)
	q.Wake()
	return nil
}

// GetAllSubtitles queues a search for every filed video of a shelf that has no subtitles, except where an earlier
// one found nothing. A *Refusal explains why not.
func (q *Queue) GetAllSubtitles(ctx context.Context, of store.Shelf, want store.Subtitles) (store.AskedSubtitles, error) {
	if err := checkSubtitles(want); err != nil {
		return store.AskedSubtitles{}, err
	}
	asked, err := q.Store.AskAllSubtitles(ctx, of, want, siteKey)
	if err == nil && asked.Queued > 0 {
		q.Changes.Reload()
		q.Wake()
	}
	return asked, err
}

func checkSubtitles(want store.Subtitles) error {
	if len(want.Langs) == 0 {
		return &Refusal{Text: "Choose at least one language, such as en."}
	}
	if err := ytdlp.ValidateProfile(model.Profile{SubLangs: want.Langs}); err != nil {
		return &Refusal{Text: Sentence(err)}
	}
	return nil
}

// ---- Doing it ----

// subtitles does the work of a job. begun is set if its files were being filed when something interrupted it.
func (q *Queue) subtitles(r *run, library model.Library, begun bool) error {
	if r.item.State != model.ItemHave {
		return filing.ErrVideoGone
	}
	if !begun {
		if err := q.fetchSubtitles(r, library); err != nil {
			q.discard(context.WithoutCancel(r.ctx), r.job) // half a file is worth nothing
			return err
		}
		q.crashAt("downloaded")
	}
	return q.fileSubtitles(r, library)
}

func (q *Queue) fetchSubtitles(r *run, library model.Library) error {
	if err := filing.CheckLibrary(library.Path); err != nil {
		return err
	}
	if _, err := q.filedVideo(r.ctx, r.item.ID, library); err != nil {
		return err // before the site is asked for nothing
	}
	runner, release := q.runnerFor(r)
	defer release()
	if err := q.Store.SetJobVersion(r.ctx, r.job, r.version); err != nil {
		return err
	}
	// The extra options of the library's quality say how to treat the site.
	profile, err := q.profile(r.ctx, 0, library)
	if err != nil {
		return err
	}
	profile.SubLangs, profile.AutoSubs = r.job.Subtitles.Langs, r.job.Subtitles.Auto
	r.meter.stage(StageSubtitles)
	q.Changes.Item(r.job.ItemID)
	r.noSubtitles, err = withCookies(r.ctx, q, r.item.Media.URL, func(cookies string) ([]string, error) {
		// Each try starts from an empty folder: see Runner.Subtitles.
		if err := filing.DiscardStaging(library, r.job.ID, r.item.Media); err != nil {
			return nil, err
		}
		dir, err := filing.PrepareStaging(library, r.job.ID, r.item.Media)
		if err != nil {
			return nil, err
		}
		_, none, err := runner.Subtitles(r.ctx, ytdlp.Request{URL: r.item.Media.URL, Dir: dir, Profile: profile, Cookies: cookies})
		return none, err
	})
	return err
}

// fileSubtitles puts what was fetched beside the video and records it, or that there was nothing. Like file, it is
// not interrupted.
func (q *Queue) fileSubtitles(r *run, library model.Library) error {
	ctx := context.WithoutCancel(r.ctx)
	q.shelves.RLock()
	defer q.shelves.RUnlock()
	video, err := q.filedVideo(ctx, r.item.ID, library)
	if err != nil {
		return err
	}
	journal := watchedJournal{Journal: q.Store.FilingJournal(r.job), saved: func() { q.crashAt("journal") }}
	added, err := filing.AddSubtitles(ctx, r.job.ID, library, r.item.Media, video.Path, journal)
	if err != nil {
		return err
	}
	q.crashAt("filed")
	files := make([]store.File, len(added))
	for i, file := range added {
		files[i] = store.File{LibraryID: library.ID, Path: file.Path, Kind: string(file.Kind), Size: file.Size,
			ProfileID: video.ProfileID, Found: file.Found, ModifiedAt: file.ModifiedAt}
	}
	missing := r.missingSubtitles(video.Path, added)
	slog.Info("looked for subtitles", "title", r.item.Media.Title, "site", r.job.Site, "found", len(files), "lost", len(missing.Lost))
	return q.Store.CompleteSubtitles(ctx, r.job, files, missing)
}

// missingSubtitles sorts the languages that were asked for and are not among the files that came. After a crash
// dlish does not know any more why one is missing, and calls it lost, which only means asking again.
func (r *run) missingSubtitles(videoPath string, came []filing.File) (missing store.MissingSubtitles) {
	prefix := strings.TrimSuffix(videoPath, path.Ext(videoPath)) + "."
	for _, wanted := range r.job.Subtitles.Langs {
		switch {
		case slices.ContainsFunc(came, func(file filing.File) bool {
			return ytdlp.IsLanguage(wanted, strings.TrimSuffix(strings.TrimPrefix(file.Path, prefix), path.Ext(file.Path)))
		}):
		case slices.Contains(r.noSubtitles, wanted):
			missing.None = append(missing.None, wanted)
		default:
			missing.Lost = append(missing.Lost, wanted)
		}
	}
	return missing
}

// filedVideo returns the video itself among an item's files. It returns filing.ErrVideoGone if that is not there
// although the library is.
func (q *Queue) filedVideo(ctx context.Context, itemID int64, library model.Library) (store.File, error) {
	files, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return store.File{}, err
	}
	at := slices.IndexFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileMedia) })
	if at < 0 {
		return store.File{}, filing.ErrVideoGone
	}
	opened, err := filing.OpenFiled(library, files[at].Path)
	if errors.Is(err, fs.ErrNotExist) {
		return store.File{}, filing.ErrVideoGone
	}
	if err != nil {
		return store.File{}, err
	}
	return files[at], opened.Close()
}

// ---- Ending early ----

// isOneOfMany reports whether a job is a search for subtitles that nobody asked for by itself.
func isOneOfMany(job store.Job) bool {
	return job.Kind == store.JobSubtitles && job.Priority <= store.PriorityBackfill
}

func (q *Queue) pauseSubtitles(ctx context.Context, site string, until time.Time) {
	if err := q.Store.PauseSubtitles(ctx, site, until); err != nil {
		slog.Error("pausing searches for subtitles", "error", err)
	}
}

// dropIfGone ends a search that failed if its video is not on disk any more, whatever it failed of. As long as it
// was open, nobody could download the video again. It takes back what the search had filed.
func (q *Queue) dropIfGone(ctx context.Context, r *run) bool {
	item, err := q.Store.GetItem(ctx, r.item.ID)
	if err == nil {
		item, err = q.CheckStillThere(ctx, item)
	}
	if err != nil || item.State == model.ItemHave {
		return false // the failure itself is then what to report
	}
	if err := q.undoFiling(ctx, r.job); err != nil {
		slog.Error("taking back subtitles", "error", err)
		return false
	}
	if err := q.Store.DropJob(ctx, r.job); err != nil {
		slog.Error("dropping a search for subtitles", "error", err)
		return false
	}
	q.discard(ctx, r.job)
	return true
}

// isHopeless reports whether a search that was one of many failed because the site does not show the video any
// more, or only to paying members. There are then no subtitles to be had, as if it had none. Nobody has to
// decide anything, and an old channel can have hundreds. Whoever asks for one video is told why.
func isHopeless(job store.Job, class model.ErrorClass) bool {
	return isOneOfMany(job) &&
		slices.Contains([]model.ErrorClass{model.ErrUnavailable, model.ErrMembersOnly, model.ErrUnsupported}, class)
}

// dropSubtitles ends a search for a video that is about to be deleted, in whatever state it is, and takes back what it
// had filed. While it files it returns store.ErrFiling, which passes in moments.
func (q *Queue) dropSubtitles(ctx context.Context, itemID int64) error {
	job, err := q.Store.OpenJob(ctx, itemID)
	if errors.Is(err, store.ErrNotFound) || err == nil && job.Kind != store.JobSubtitles {
		return nil
	}
	if err == nil {
		err = q.Cancel(ctx, job.ID)
	}
	if errors.Is(err, store.ErrNotFound) {
		return nil // it has just ended
	}
	return err
}
