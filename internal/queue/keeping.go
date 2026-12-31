// Deleting videos: one that a person chose, and those a subscription no longer keeps. Many at once, and whole
// shows, are in deleting.go.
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
	// Signal before waiting for shelves. A move can then restore the old
	// names before deletion examines them. Release before deleteNow locks.
	defer q.requestDeletion(itemID)()
	q.mu.Lock()
	done := q.moving[itemID]
	q.mu.Unlock()
	if done != nil {
		select {
		case <-done:
		case <-ctx.Done():
			return Deleted{}, ctx.Err()
		}
	}
	q.shelves.RLock()
	recoveryErr := q.awaitingRecovery(ctx, itemID)
	q.shelves.RUnlock()
	if recoveryErr != nil {
		return Deleted{}, recoveryErr
	}
	ok, err := q.Store.CanDeleteItem(ctx, itemID)
	if err != nil {
		return Deleted{}, err
	}
	if !ok {
		return Deleted{}, errNothingToDelete
	}
	files, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return Deleted{}, err
	}
	fates, err := q.examine(ctx, files)
	if err != nil {
		return Deleted{}, err
	}
	if len(files) > 0 && !slices.Contains(fates, filing.FateGoes) {
		return Deleted{}, &Refusal{Known: true, Text: whyNone(fates)}
	}
	if err := q.dropSubtitles(ctx, itemID); errors.Is(err, store.ErrFiling) {
		return Deleted{}, &Refusal{Known: true, Text: "Its subtitles are being filed right now. Try again in a moment."}
	} else if err != nil {
		return Deleted{}, err
	}
	away, err := q.awayForOld(ctx, itemID)
	if err != nil {
		return Deleted{}, err
	}
	deleted, err := q.deleteNow(ctx, itemID, away)
	if err != nil {
		return Deleted{}, err
	}
	q.Changes.Item(itemID)
	q.Changes.Shows()
	q.Changes.Setup()
	return deleted, nil
}

func (q *Queue) deleteNow(ctx context.Context, itemID int64, away []int64) (Deleted, error) {
	// A regular round must not get here first and forget which files it left.
	q.shelves.Lock()
	defer q.shelves.Unlock()
	if err := q.Store.DeleteItem(ctx, itemID); errors.Is(err, store.ErrJobOpen) {
		return Deleted{}, &Refusal{Known: true, Text: "This is being downloaded again. Take it out of the queue first."}
	} else if err != nil {
		return Deleted{}, err
	}
	q.crashAt("buried")
	deleted, err := q.removeLocked(context.WithoutCancel(ctx), itemID, away)
	if err != nil {
		slog.Error("deleting the files of a video", "item", itemID, "error", err)
		deleted.Problem = Sentence(err) + " dlish tries again by itself."
	}
	return deleted, nil
}

// NoneFound says that a video has no file where dlish put it. It may be another disk that is there.
const NoneFound = "None of this video's files are where dlish put them. Someone may have moved them, or another disk is in place of the " +
	"right one. Nothing was deleted, and dlish keeps its record of them."

// NoneOurs says that nothing of a video may be deleted. On a share that shows other times than before, as some
// do after a change to summer time, that is every file.
const NoneOurs = "None of this video's files can be deleted: dlish did not write them, or they have changed since. Nothing was deleted, " +
	"and dlish keeps its record of them."

func whyNone(fates []filing.Fate) string {
	if slices.Contains(fates, filing.FateStays) {
		return NoneOurs
	}
	return NoneFound
}

// TakeOff notes that a video whose files are all gone is no longer on disk. It leaves Watch and can be
// downloaded again. A *Refusal explains why not.
func (q *Queue) TakeOff(ctx context.Context, itemID int64) error {
	q.shelves.RLock()
	defer q.shelves.RUnlock()
	if err := q.awaitingRecovery(ctx, itemID); err != nil {
		return err
	}
	item, err := q.Store.GetItem(ctx, itemID)
	if err != nil {
		return err
	}
	if item.State != model.ItemHave {
		return errNothingToDelete
	}
	files, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return err
	}
	fates, err := q.examine(ctx, files)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(fates, func(fate filing.Fate) bool { return fate != filing.FateGone }) {
		return &Refusal{Known: true, Text: "Some of this video's files are there after all, so it stays."}
	}
	if err := q.awaitingRecovery(ctx, itemID); err != nil {
		return err
	}
	if err := q.Store.MarkMissing(ctx, itemID); err != nil {
		return err
	}
	q.Changes.Item(itemID)
	q.Changes.Shows()
	q.Changes.Setup()
	return nil
}

// Doomed is one file of a video, and what deleting the video would do with it.
type Doomed struct {
	Path string // in full
	File store.File
	Fate filing.Fate
}

// PreviewDelete says what Delete would do now, file by file, and changes nothing. A *Refusal explains why
// it would do nothing.
func (q *Queue) PreviewDelete(ctx context.Context, itemID int64) ([]Doomed, error) {
	ok, err := q.Store.CanDeleteItem(ctx, itemID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errNothingToDelete
	}
	files, err := q.Store.ListFiles(ctx, itemID)
	if err != nil {
		return nil, err
	}
	fates, err := q.examine(ctx, files)
	if err != nil {
		return nil, err
	}
	doomed := make([]Doomed, len(files))
	for i, file := range files {
		library, err := q.Store.GetLibrary(ctx, file.LibraryID)
		if err != nil {
			return nil, err
		}
		doomed[i] = Doomed{Path: filepath.Join(library.Path, filepath.FromSlash(file.Path)), File: file, Fate: fates[i]}
	}
	return doomed, nil
}

var errNothingToDelete = &Refusal{Known: true, Text: "There is nothing to delete: dlish has no file of this video."}

// examine says what deleting would do with each file. A *Refusal says that one cannot be looked at, as
// when its disk is away.
func (q *Queue) examine(ctx context.Context, files []store.File) ([]filing.Fate, error) {
	fates, unseen, err := q.lookAt(ctx, files)
	if err == nil && unseen != nil {
		err = &Refusal{Known: true, Text: Sentence(unseen) + " Nothing was deleted."}
	}
	return fates, err
}

// lookAt is examine for many videos, where one file must not hold up the others: unseen says why some cannot be looked
// at, and a *Refusal only that a library is away.
func (q *Queue) lookAt(ctx context.Context, files []store.File) (fates []filing.Fate, unseen, err error) {
	fates = make([]filing.Fate, len(files))
	for _, id := range librariesOf(files) {
		library, err := q.Store.GetLibrary(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if err := q.refuseAway(library); err != nil {
			return nil, nil, err
		}
		var places []int // in files, of those in this library
		var filed []filing.File
		for i, file := range files {
			if file.LibraryID == id {
				places, filed = append(places, i), append(filed, asFiled(file))
			}
		}
		found, trouble, err := filing.Examine(library, filed)
		if err != nil {
			return nil, nil, &Refusal{Known: true, Text: Sentence(err) + " Nothing was deleted."}
		}
		if trouble != nil { // the disk may have gone while it looked
			if err := q.refuseAway(library); err != nil {
				return nil, nil, err
			}
			unseen = errors.Join(unseen, trouble)
		}
		for i, at := range places {
			fates[at] = found[i]
		}
	}
	return fates, unseen, nil
}

// refuseAway returns a *Refusal if a library has a problem.
func (q *Queue) refuseAway(library model.Library) error {
	if problem := q.checkLibrary(library, false).Problem; problem != "" {
		return &Refusal{Known: true, Text: problem + " Nothing was deleted."}
	}
	return nil
}

func asFiled(file store.File) filing.File {
	return filing.File{Path: file.Path, Kind: filing.FileKind(file.Kind), Size: file.Size, Found: file.Found, ModifiedAt: file.ModifiedAt}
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

// removeFiles deletes what is on record of a deleted video, and then the record. If someone asked for the video again
// meanwhile, its files stay until a new copy is filed, which may turn out to be the same ones. Of a video that has a
// new copy it deletes what is left of the one that was deleted.
func (q *Queue) removeFiles(ctx context.Context, itemID int64) (Deleted, error) {
	away, err := q.awayForOld(ctx, itemID) // before the lock, as a dead disk takes a while
	if err != nil {
		return Deleted{}, err
	}
	// Nothing may be filed meanwhile: it could be this video, or go to the folder that is now empty.
	q.shelves.Lock()
	defer q.shelves.Unlock()
	return q.removeLocked(ctx, itemID, away)
}

func (q *Queue) removeLocked(ctx context.Context, itemID int64, away []int64) (Deleted, error) {
	var deleted Deleted
	recorded, err := q.Store.FilesToRemove(ctx, itemID)
	if err != nil {
		return deleted, err
	}
	unused, err := q.withoutUsed(ctx, itemID, recorded, away)
	if err != nil {
		return deleted, err
	}
	for _, id := range librariesOf(unused) {
		library, err := q.Store.GetLibrary(ctx, id)
		if err != nil {
			return deleted, err
		}
		var files []filing.File
		for _, file := range unused {
			if file.LibraryID == id {
				files = append(files, asFiled(file))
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
	q.crashAt("removed")
	return deleted, q.Store.ForgetFiles(ctx, itemID, recorded)
}

// hasOld reports whether files of a deleted copy of a video are still to go. If that cannot be read, the regular round
// finds them.
func (q *Queue) hasOld(ctx context.Context, itemID int64) bool {
	files, err := q.Store.FilesToRemove(ctx, itemID)
	return err == nil && slices.ContainsFunc(files, func(file store.File) bool { return file.Kind == store.FileOld })
}

// awayForOld returns the libraries that are away if a video has old files, which are compared with others. Without any
// it does not look, so that a dead disk holds up no other deletion.
func (q *Queue) awayForOld(ctx context.Context, itemID int64) ([]int64, error) {
	if !q.hasOld(ctx, itemID) {
		return nil, nil
	}
	return q.awayLibraries(ctx)
}

// withoutUsed leaves out the old files that may be the same on disk as one that stays, in whatever library. It returns an
// error if that cannot be told now, and then nothing may be deleted.
func (q *Queue) withoutUsed(ctx context.Context, itemID int64, recorded []store.File, away []int64) (unused []store.File, err error) {
	for _, file := range recorded {
		if file.Kind != store.FileOld {
			unused = append(unused, file)
			continue
		}
		others, err := q.Store.MayBeSame(ctx, itemID, file)
		if err != nil {
			return nil, err
		}
		places, err := q.placesOf(ctx, append(others, file), away)
		if err != nil {
			return nil, err
		}
		last := len(places) - 1
		if isUsed, err := q.sameFile.MayBeAny(places[last], places[:last]); err != nil {
			return nil, err
		} else if !isUsed {
			unused = append(unused, file)
		}
	}
	return unused, nil
}

// placesOf says where files are. It returns an error if one is in a library that is away.
func (q *Queue) placesOf(ctx context.Context, files []store.File, away []int64) ([]filing.Place, error) {
	libraries := map[int64]model.Library{}
	for _, id := range librariesOf(files) {
		library, err := q.Store.GetLibrary(ctx, id)
		if err != nil {
			return nil, err
		}
		if slices.Contains(away, id) {
			return nil, fmt.Errorf("comparing with the files of library %q: %w", library.Name, filing.ErrNotMounted)
		}
		libraries[id] = library
	}
	places := make([]filing.Place, len(files))
	for i, file := range files {
		places[i] = filing.Place{Library: libraries[file.LibraryID], Path: file.Path}
	}
	return places, nil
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
	q.wakeDeletions() // a deleted show may have waited for that
}

// finishDeleting removes the files of every deleted video that still has some, and of earlier copies. Those on a disk that is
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
		files, err := q.Store.FilesToRemove(ctx, id)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if slices.ContainsFunc(librariesOf(files), func(id int64) bool { return slices.Contains(away, id) }) {
			continue
		}
		if _, err := q.removeFiles(ctx, id); errors.Is(err, filing.ErrNotMounted) {
			slog.Info("an earlier copy of a video waits for a library that is away", "item", id, "error", err)
			continue
		} else if err != nil {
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

// Excess returns what the limits of a subscription, as it is given, would delete, the newest first. Videos on a
// disk that is away count, because they go once it is back. unclear is as in store.ListSpare.
func (q *Queue) Excess(ctx context.Context, show store.Show) (spare []store.Spare, unclear int, err error) {
	if show.Keep.IsZero() {
		return nil, 0, nil
	}
	away, err := q.awayLibraries(ctx)
	if err != nil {
		return nil, 0, err
	}
	return q.spare(ctx, show, nil, away)
}

// spare returns what limits delete, without the videos in the libraries skip. It passes over a video whose
// own file someone has changed, replaced or moved: that is not dlish's to judge, so all of the video stays.
// Of videos in the libraries unseen, that cannot be told.
func (q *Queue) spare(ctx context.Context, show store.Show, skip, unseen []int64) (spare []store.Spare, unclear int, err error) {
	found, unclear, err := q.Store.ListSpare(ctx, show, skip)
	if err != nil {
		return nil, 0, err
	}
	for _, one := range found {
		files, err := q.Store.ListFiles(ctx, one.ItemID)
		if err != nil {
			return nil, 0, err
		}
		if !slices.ContainsFunc(librariesOf(files), func(id int64) bool { return slices.Contains(unseen, id) }) && !q.isAsFiled(ctx, files) {
			continue
		}
		spare = append(spare, one)
	}
	return spare, unclear, nil
}

// isAsFiled reports whether a video's own file is certainly there as dlish left it.
func (q *Queue) isAsFiled(ctx context.Context, files []store.File) bool {
	files = slices.DeleteFunc(slices.Clone(files), func(file store.File) bool { return file.Kind != string(filing.FileMedia) })
	fates, err := q.examine(ctx, files)
	return err == nil && len(files) > 0 && !slices.ContainsFunc(fates, func(fate filing.Fate) bool { return fate != filing.FateGoes })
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
		if !useDays {
			show.Keep.Days = 0
		}
		spare, _, err := q.spare(ctx, show, away, nil)
		if err != nil {
			return err
		}
		if len(spare) == 0 {
			continue
		}
		ids := make([]int64, len(spare))
		for i, one := range spare {
			ids[i] = one.ItemID
		}
		gone, err := q.Store.Expire(ctx, show.ID, ids, useDays)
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
	var why map[int64]store.LeftOut
	if !isTooOld {
		if why, err = q.reasonsAgainst(r, shows); err != nil || len(why) < max(len(shows), 1) {
			return err
		}
	}
	err = q.Store.LeaveOut(r.ctx, r.job, store.Judged{NotBefore: r.item.NotBefore, Shows: len(shows), IsTooOld: isTooOld, Why: why})
	if errors.Is(err, store.ErrWanted) {
		return nil // someone came to want it since this run began
	}
	return cmp.Or(err, errLeftOut)
}

// reasonsAgainst says for each show that does not want the video why. A limit counts only if no other show
// lists the video as wanted, because that is also when it deletes.
func (q *Queue) reasonsAgainst(r *run, shows []store.Show) (map[int64]store.LeftOut, error) {
	why := map[int64]store.LeftOut{}
	for _, show := range shows {
		media := r.item.Media
		if show.Skip.Media(media) {
			why[show.ID] = store.LeftOutSkipped
			if media.IsMembersOnly = false; !show.Skip.Media(media) {
				why[show.ID] = store.LeftOutMembers
			}
			continue
		}
		if len(shows) > 1 {
			continue
		}
		// The first check precedes allocation of an episode number.
		item := r.item
		if item.SeriesKey == "" {
			item.SeriesKey = filing.Request{Media: item.Media, Playlist: &show.Listing}.SeriesKey()
		}
		hasRoom, err := q.Store.HasRoom(r.ctx, show, item)
		if err != nil {
			return nil, err
		}
		if !hasRoom {
			why[show.ID] = store.LeftOutNoRoom
		}
	}
	return why, nil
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

func (q *Queue) awaitingRecovery(ctx context.Context, id int64) error {
	pending, err := q.Store.PendingRename(ctx, id)
	if pending {
		return &Refusal{Known: true, Text: "This video is still moving. Try again when it finishes."}
	}
	return err
}
