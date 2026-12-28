// Deleting videos: one that a person chose, and those a subscription no longer keeps.
//
// The database says first that a video is deleted, and its files go after. Whatever interrupts that, a
// later round finishes it. Only files dlish wrote and nobody changed are ever removed: filing.Remove.
package queue

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

// Deleted is what became of the files of a deleted video.
type Deleted struct {
	// Left are files that stay, as full paths: dlish did not write them, or they have changed since.
	Left []string
	// Problem is a sentence if files could not be deleted yet. dlish tries again by itself.
	Problem string
}

// Delete deletes a video's files and keeps its entry, so that it is not fetched again unless someone
// asks. A *Refusal explains why not.
func (q *Queue) Delete(ctx context.Context, itemID int64) (Deleted, error) {
	item, err := q.Store.GetItem(ctx, itemID)
	if err != nil {
		return Deleted{}, err
	}
	if item.State != model.ItemHave && item.State != model.ItemMissing {
		return Deleted{}, &Refusal{Known: true, Text: "There is nothing to delete: dlish has no file of this video."}
	}
	files, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return Deleted{}, err
	}
	for _, libraryID := range librariesOf(files) {
		library, err := q.Store.GetLibrary(ctx, libraryID)
		if err != nil {
			return Deleted{}, err
		}
		if problem := q.checkLibrary(library, false).Problem; problem != "" {
			return Deleted{}, &Refusal{Known: true, Text: problem + " Nothing was deleted."}
		}
	}
	if err := q.Store.DeleteItem(ctx, itemID); errors.Is(err, store.ErrJobOpen) {
		return Deleted{}, &Refusal{Known: true, Text: "This is being downloaded again. Take it out of the queue first."}
	} else if err != nil {
		return Deleted{}, err
	}
	deleted, err := q.removeFiles(context.WithoutCancel(ctx), itemID)
	if err != nil {
		slog.Error("deleting the files of a video", "item", itemID, "error", err)
		deleted.Problem = Sentence(err) + " dlish tries again by itself."
	}
	q.Changes.Item(itemID)
	q.Changes.Shows()
	q.Changes.Setup()
	return deleted, nil
}

func librariesOf(files []store.File) []int64 {
	var ids []int64
	for _, file := range files {
		if !slices.Contains(ids, file.LibraryID) {
			ids = append(ids, file.LibraryID)
		}
	}
	return ids
}

// removeFiles deletes what is on record of a deleted video, and then the record. If someone asked for
// the video again meanwhile, it does nothing.
func (q *Queue) removeFiles(ctx context.Context, itemID int64) (Deleted, error) {
	// Nothing may be filed meanwhile: it could be this video, or go to the folder that is now empty.
	q.shelves.Lock()
	defer q.shelves.Unlock()
	var deleted Deleted
	item, err := q.Store.GetItem(ctx, itemID)
	if err != nil || item.State != model.ItemDeleted {
		return deleted, err
	}
	recorded, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return deleted, err
	}
	for _, id := range librariesOf(recorded) {
		library, err := q.Store.GetLibrary(ctx, id)
		if err != nil {
			return deleted, err
		}
		var files []filing.File
		for _, file := range recorded {
			if file.LibraryID == id {
				files = append(files, filing.File{Path: file.Path, Kind: filing.FileKind(file.Kind), Size: file.Size, Found: file.Found})
			}
		}
		left, err := filing.Remove(library, files)
		for _, file := range left {
			slog.Info("left a file that is not dlish's own, or was changed", "library", library.Name, "file", file.Path)
			deleted.Left = append(deleted.Left, filepath.Join(library.Path, filepath.FromSlash(file.Path)))
		}
		if err != nil {
			return deleted, err
		}
	}
	return deleted, q.Store.ForgetFiles(ctx, itemID)
}

// ---- What subscriptions keep ----

// keepTidy deletes what subscriptions no longer keep, and finishes what was interrupted, until ctx ends.
func (q *Queue) keepTidy(ctx context.Context) {
	clock := newSteadyClock(time.Now())
	next := time.After(0)
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wakeTidy:
		case <-next:
			next = time.After(q.schedule.tidy)
		}
		q.tidy(ctx, clock.isSteady(time.Now()))
	}
}

// Tidy makes that happen soon, as after a change of what a subscription keeps.
func (q *Queue) Tidy() {
	select {
	case q.wakeTidy <- struct{}{}:
	default:
	}
}

func (q *Queue) tidy(ctx context.Context, useDays bool) {
	if err := q.expire(ctx, useDays); err != nil && ctx.Err() == nil {
		slog.Error("looking for videos that are no longer kept", "error", err)
	}
	if err := q.finishDeleting(ctx); err != nil && ctx.Err() == nil {
		slog.Error("deleting the files of videos", "error", err)
	}
}

// finishDeleting removes the files of every deleted video that still has some. Those on a disk that is
// away wait until it is back.
func (q *Queue) finishDeleting(ctx context.Context) error {
	buried, err := q.Store.BuriedItems(ctx)
	if err != nil || len(buried) == 0 {
		return err
	}
	away, err := q.awayLibraries(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range buried {
		files, err := q.Store.ListFiles(ctx, id)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if slices.ContainsFunc(librariesOf(files), func(id int64) bool { return slices.Contains(away, id) }) {
			continue
		}
		if _, err := q.removeFiles(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("item %d: %w", id, err))
			continue
		}
		q.Changes.Item(id)
	}
	return errors.Join(failures...)
}

// awayLibraries returns those whose disk does not answer or has a problem.
func (q *Queue) awayLibraries(ctx context.Context) ([]int64, error) {
	libraries, err := q.Store.ListLibraries(ctx)
	if err != nil {
		return nil, err
	}
	var away []int64
	for _, library := range libraries {
		if q.checkLibrary(library, false).Problem != "" {
			away = append(away, library.ID)
		}
	}
	return away, nil
}

// expire marks what the limits of subscriptions leave over. Where a disk is away nothing is marked.
func (q *Queue) expire(ctx context.Context, useDays bool) error {
	shows, err := q.Store.ListSubscriptions(ctx)
	if err != nil {
		return err
	}
	shows = slices.DeleteFunc(shows, func(show store.Show) bool { return show.Keep.IsZero() || show.Paused })
	if len(shows) == 0 {
		return nil
	}
	away, err := q.awayLibraries(ctx)
	if err != nil {
		return err
	}
	for _, show := range shows {
		gone, err := q.Store.Expire(ctx, show.ID, away, useDays)
		if err != nil {
			return err
		}
		if len(gone) > 0 {
			slog.Info("a subscription keeps only its newest videos", "show", show.ID, "deleted", len(gone))
			for _, id := range gone {
				q.Changes.Item(id)
			}
			q.Changes.Shows()
			q.Changes.Setup()
		}
	}
	return nil
}

const (
	// settleTime is how long the clock must have run evenly before anything is deleted for its age. A
	// machine can start with a wrong date and correct it later, and what is deleted then is gone.
	settleTime = time.Hour
	clockSlack = 10 * time.Minute
)

// steadyClock notices when the machine's date is changed.
type steadyClock struct{ since time.Time }

func newSteadyClock(now time.Time) *steadyClock { return &steadyClock{now} }

func (c *steadyClock) isSteady(now time.Time) bool {
	ran := now.Sub(c.since)                     // by the clock that only counts
	shown := now.Round(0).Sub(c.since.Round(0)) // by the date
	if !agree(ran, shown) {
		c.since = now
		return false
	}
	return ran >= settleTime
}

func agree(ran, shown time.Duration) bool { return (shown - ran).Abs() <= clockSlack }

// ---- What subscriptions leave out ----

// leaveUnwanted ends a run whose video none of its shows want, now that its own page was read: it is
// too old, a kind they skip, or older than all they keep. It returns errLeftOut then.
func (q *Queue) leaveUnwanted(r *run) error {
	published := r.item.Media.PublishedAt
	isTooOld := !published.IsZero() && published.Before(r.item.NotBefore)
	if r.item.Asked && !isTooOld {
		return nil
	}
	shows, err := q.Store.ShowsWanting(r.ctx, r.item.ID)
	if err != nil {
		return err
	}
	if !isTooOld {
		if isWanted, err := q.isWantedBy(r, shows); err != nil || isWanted {
			return err
		}
	}
	err = q.Store.LeaveOut(r.ctx, r.job, store.Judged{NotBefore: r.item.NotBefore, Shows: len(shows), IsTooOld: isTooOld})
	if errors.Is(err, store.ErrWanted) {
		return nil // someone came to want it since this run began
	}
	return cmp.Or(err, errLeftOut)
}

// isWantedBy reports whether any of the shows neither skips the video nor has enough newer ones. A video
// of no show at all is wanted.
func (q *Queue) isWantedBy(r *run, shows []store.Show) (bool, error) {
	for _, show := range shows {
		if show.Skip.Media(r.item.Media) {
			continue
		}
		if hasRoom, err := q.Store.HasRoom(r.ctx, show, r.item); err != nil || hasRoom {
			return hasRoom, err
		}
	}
	return len(shows) == 0, nil
}

// membersOnly leaves a video out that only paying members may watch, if all of its shows skip those.
// Otherwise it returns err as it is.
func (q *Queue) membersOnly(r *run, err error) error {
	var engine *ytdlp.Error
	if !errors.As(err, &engine) || engine.Class != model.ErrMembersOnly {
		return err
	}
	r.item.Media.IsMembersOnly = true
	return cmp.Or(q.leaveUnwanted(r), err)
}
