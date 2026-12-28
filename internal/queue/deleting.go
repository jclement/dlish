// Deleting whole shows and many videos at once.
//
// A person is first shown what goes, what stays and why: PlanDeletion. StartDeletion takes the videos they agreed
// to and refuses if it would take any other. It only notes them, so it answers at once. The files go afterwards,
// one video at a time, with every file looked at once more just before: keepDeleting.
package queue

import (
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
)

// ---- The question ----

// Why is why a video stays although someone wants to delete it.
type Why string

// The reasons.
const (
	WhyChanged Why = "changed" // dlish did not write the video's own file, or it has changed since
	WhyMissing Why = "missing" // the file is not where dlish put it: moved, or on another disk
	WhyFiling  Why = "filing"  // it is being put into the library, or that stopped half way
	WhyUnseen  Why = "unseen"  // a file of it cannot be looked at, as in a folder without permission to read
)

// DeletePlan is what deleting comes to.
type DeletePlan struct {
	Goes []DoomedVideo
	// Choose are videos that go only if a person says so for each: see store.Candidate.NeedsChoice.
	Choose []DoomedVideo
	Stays  []StayingVideo
	// LeftFiles are files that stay although their video goes or may go, as full paths: dlish did not write them,
	// or they have changed since.
	LeftFiles []string
	ShowFiles []ShowFile
	Shows     []store.Show // that go as a whole
	// IsUnsure is set if nobody noted whether dlish wrote some of the files that go.
	IsUnsure bool
}

// DoomedVideo is a video that goes, or may go. Its Bytes are those of the files that go.
type DoomedVideo struct {
	store.Candidate
	// HasFiles is set if files of it go. One that waits in the queue can have some from an earlier time.
	HasFiles bool
}

// StayingVideo is a video that cannot be deleted now.
type StayingVideo struct {
	store.Candidate
	Why Why
}

// ShowFile is a file of a show that goes as a whole, as a full path. It goes only once the show has no video left.
type ShowFile struct {
	Path string
	Goes bool // false if dlish did not write it, does not know who did, or it has changed since
}

var errNothingLeft = &Refusal{Known: true, Text: "There is nothing to delete here any more."}

// PlanDeletion says what deleting a scope would do now, and changes nothing. A *Refusal explains why it would
// do nothing, as when a disk is away.
func (q *Queue) PlanDeletion(ctx context.Context, scope store.Scope) (DeletePlan, error) {
	doom, err := q.Store.FindDoom(ctx, scope)
	if err != nil {
		return DeletePlan{}, err
	}
	if err := q.canDelete(ctx, doom); err != nil {
		return DeletePlan{}, err
	}
	plan := DeletePlan{Shows: doom.Shows}
	files, fates, err := q.examineAll(ctx, doom.Videos)
	if err != nil {
		return plan, err
	}
	for _, video := range doom.Videos {
		if err := q.planVideo(ctx, &plan, video, files[video.ItemID], fates[video.ItemID]); err != nil {
			return plan, err
		}
	}
	plan.ShowFiles, err = q.planShowFiles(ctx, doom.Places)
	return plan, err
}

// planVideo puts a video where it belongs in the plan. One that waits in the queue always leaves it. What is there of
// it from an earlier time goes by the same rules as other files, and else stays.
func (q *Queue) planVideo(ctx context.Context, plan *DeletePlan, video store.Candidate, files []store.File, fates []filing.Fate) error {
	state := video.State
	// A cancelled replacement leaves the same records as one still in the queue.
	if video.IsQueued || state == model.ItemWanted {
		state = model.ItemMissing
	}
	why := whyStays(state, files, fates)
	switch {
	case video.IsFiling:
		plan.Stays = append(plan.Stays, StayingVideo{video, WhyFiling})
		return nil
	case why != "" && !video.IsQueued:
		plan.Stays = append(plan.Stays, StayingVideo{video, why})
		return nil
	case why != "":
		for i := range fates {
			if fates[i] == filing.FateGoes {
				fates[i] = filing.FateStays
			}
		}
	}
	shown := DoomedVideo{Candidate: video}
	if err := q.addFiles(ctx, plan, &shown, files, fates); err != nil {
		return err
	}
	if video.NeedsChoice() {
		plan.Choose = append(plan.Choose, shown)
	} else {
		plan.Goes = append(plan.Goes, shown)
	}
	return nil
}

// canDelete refuses if nothing is left to delete, or if a disk is away.
func (q *Queue) canDelete(ctx context.Context, doom store.Doom) error {
	if len(doom.Videos) == 0 && !slices.ContainsFunc(doom.Shows, func(show store.Show) bool { return show.Subscribed }) {
		return errNothingLeft
	}
	checked := map[int64]bool{0: true}
	for _, video := range doom.Videos {
		if checked[video.LibraryID] {
			continue
		}
		checked[video.LibraryID] = true
		library, err := q.Store.GetLibrary(ctx, video.LibraryID)
		if err != nil {
			return err
		}
		if problem := q.checkLibrary(library, false).Problem; problem != "" {
			return &Refusal{Known: true, Text: library.Name + ": " + problem + " Nothing was deleted."}
		}
	}
	return nil
}

// examineAll looks at the files of all videos together, so that each library is opened only once.
func (q *Queue) examineAll(ctx context.Context, videos []store.Candidate) (map[int64][]store.File, map[int64][]filing.Fate, error) {
	files, fates := map[int64][]store.File{}, map[int64][]filing.Fate{}
	var all []store.File
	for _, video := range videos {
		if !video.IsRecorded {
			continue
		}
		its, err := q.Store.ListFiles(ctx, video.ItemID)
		if err != nil {
			return nil, nil, err
		}
		files[video.ItemID] = its
		all = append(all, its...)
	}
	found, _, err := q.lookAt(ctx, all)
	if err != nil {
		return nil, nil, err
	}
	for _, video := range videos {
		count := len(files[video.ItemID])
		fates[video.ItemID], found = found[:count], found[count:]
	}
	return files, fates, nil
}

// whyStays says why a video is passed over as a whole, or nothing if it goes. Its own file decides: one that
// someone changed or replaced is not dlish's to judge, and one that is not there may be on another disk. If it
// was noted before that the files are gone, only the entry is left to go.
func whyStays(state model.ItemState, files []store.File, fates []filing.Fate) Why {
	if len(files) == 0 || state == model.ItemMissing && !slices.ContainsFunc(fates, func(fate filing.Fate) bool { return fate != filing.FateGone }) {
		return ""
	}
	if slices.Contains(fates, filing.FateUnseen) {
		return WhyUnseen
	}
	why := WhyMissing
	for i, file := range files {
		if file.Kind != string(filing.FileMedia) {
			continue
		}
		switch fates[i] {
		case filing.FateGoes:
			return ""
		case filing.FateStays:
			why = WhyChanged
		}
	}
	return why
}

// addFiles counts what a video frees, and names its files that stay.
func (q *Queue) addFiles(ctx context.Context, plan *DeletePlan, video *DoomedVideo, files []store.File, fates []filing.Fate) error {
	video.Bytes = 0
	for i, file := range files {
		switch fates[i] {
		case filing.FateGoes:
			video.HasFiles = true
			video.Bytes += file.Size
			plan.IsUnsure = plan.IsUnsure || file.IsUnsure
		case filing.FateStays, filing.FateUnseen:
			library, err := q.Store.GetLibrary(ctx, file.LibraryID)
			if err != nil {
				return err
			}
			plan.LeftFiles = append(plan.LeftFiles, fullPath(library, file.Path))
		}
	}
	return nil
}

func fullPath(library model.Library, name string) string {
	return filepath.Join(library.Path, filepath.FromSlash(name))
}

// planShowFiles says what becomes of the files of whole shows.
func (q *Queue) planShowFiles(ctx context.Context, places []store.ShowPlace) (shown []ShowFile, err error) {
	for _, place := range places {
		library, err := q.Store.GetLibrary(ctx, place.LibraryID)
		if err != nil {
			return nil, err
		}
		folder, err := q.Store.ShowFolder(ctx, place)
		if err != nil {
			return nil, err
		}
		recorded, err := q.Store.ListShowFiles(ctx, place)
		if err != nil {
			return nil, err
		}
		fates, _, err := q.lookAt(ctx, recorded)
		if err != nil {
			return nil, err
		}
		there, err := filing.ShowFiles(library, folder)
		if err != nil {
			return nil, &Refusal{Known: true, Text: Sentence(err) + " Nothing was deleted."}
		}
		for _, name := range there {
			at := slices.IndexFunc(recorded, func(file store.File) bool { return file.Path == name })
			shown = append(shown, ShowFile{Path: fullPath(library, name), Goes: at >= 0 && fates[at] == filing.FateGoes})
		}
		for i, file := range recorded {
			if fates[i] == filing.FateUnseen {
				shown = append(shown, ShowFile{Path: fullPath(library, file.Path)})
			}
		}
	}
	return shown, nil
}

// ---- The answer ----

// Agreement is what a person said to a DeletePlan.
type Agreement struct {
	Goes   []Shown // shown as going
	Ticked []Shown // shown as needing a choice, and chosen
	Stays  []Shown // shown, and staying
}

// Shown names a video as a DeletePlan showed it. By its ID alone it could be another one by now.
type Shown struct {
	ItemID   int64
	Key      string // see store.Candidate
	HasFiles bool   // see DoomedVideo
}

// ErrNotAgreed means that deleting would not do what the person was shown: ask again.
var ErrNotAgreed = errors.New("this would not delete what you were shown")

// choose returns the videos that go, or ErrNotAgreed if any would go or stay in another way than was shown. One
// that is no longer there to delete does not matter.
func (a Agreement) choose(doom store.Doom) (store.Chosen, error) {
	goes, ticked, stays := byID(a.Goes), byID(a.Ticked), byID(a.Stays)
	chosen := store.Chosen{}
	for _, video := range doom.Videos {
		id := video.ItemID
		shown, isTicked := ticked[id]
		isGoing := isTicked
		if !isTicked {
			shown, isGoing = goes[id]
		}
		if !isGoing {
			if stays[id].Key != video.Key {
				return nil, ErrNotAgreed
			}
			continue
		}
		// It may have come in since it was shown as a line in the queue.
		hasNewFiles := video.State == model.ItemHave && video.IsRecorded && !shown.HasFiles
		if shown.Key != video.Key || video.IsFiling || hasNewFiles || !isTicked && video.NeedsChoice() {
			return nil, ErrNotAgreed
		}
		chosen[id] = shown.HasFiles
	}
	return chosen, nil
}

func byID(videos []Shown) map[int64]Shown {
	known := make(map[int64]Shown, len(videos))
	for _, video := range videos {
		known[video.ItemID] = video
	}
	return known
}

// StartDeletion does what a person agreed to. Subscriptions end and waiting videos leave the queue at once. The
// files go afterwards, however long that takes: see Deletion. It returns ErrNotAgreed, and changes nothing, if
// that would not be what they were shown. A *Refusal explains why nothing can be deleted now.
func (q *Queue) StartDeletion(ctx context.Context, scope store.Scope, agreed Agreement) error {
	doom, err := q.Store.FindDoom(ctx, scope)
	if err != nil {
		return err
	}
	if err := q.canDelete(ctx, doom); err != nil {
		return err
	}
	q.control.Lock() // no download starts or ends meanwhile
	defer q.control.Unlock()
	var chosen store.Chosen
	ended, err := q.Store.BeginDeletion(ctx, scope, func(doom store.Doom) (store.Chosen, error) {
		var err error
		if chosen, err = agreed.choose(doom); err == nil && len(chosen) == 0 && len(doom.Shows) == 0 {
			err = &Refusal{Text: "Tick at least one video."}
		}
		return chosen, err
	})
	if errors.Is(err, store.ErrFiling) {
		return ErrNotAgreed
	}
	if err != nil {
		return err
	}
	slog.Info("deleting videos that a person chose", "videos", len(chosen), "shows", len(doom.Shows))
	for _, job := range ended {
		q.abandon(job)
	}
	q.Changes.Reload()
	q.Changes.Status()
	q.Changes.Setup()
	q.wakeDeletions()
	return nil
}

// abandon stops the worker of a job that was cancelled. What it downloaded goes once it has stopped, or later if
// it was not running.
func (q *Queue) abandon(job store.Job) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if r := q.runs[job.ID]; r != nil {
		r.cancel(errCancelled)
	} else if job.YtdlpVersion != "" { // it has run before
		q.abandoned = append(q.abandoned, job)
	}
}

// ---- Doing it ----

// Deletion says how far the deleting is. problem is a sentence if it cannot go on now.
func (q *Queue) Deletion(ctx context.Context) (deletion store.Deletion, problem string, err error) {
	deletion, err = q.Store.GetDeletion(ctx)
	if err != nil || deletion.Waiting == 0 {
		return deletion, "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	return deletion, q.deleteProblem, nil
}

func (q *Queue) wakeDeletions() {
	select {
	case q.wakeDelete <- struct{}{}:
	default:
	}
}

// keepDeleting deletes what people agreed to until ctx ends, and first what was left when dlish stopped. What a
// disk holds that is away waits until it is back.
func (q *Queue) keepDeleting(ctx context.Context) {
	for {
		isWaiting, err := q.deleteAgreed(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("deleting videos that a person chose", "error", err)
		}
		var again <-chan time.Time
		if isWaiting || err != nil {
			again = time.After(q.schedule.health)
		}
		select {
		case <-ctx.Done():
			return
		case <-q.wakeDelete:
		case <-again:
		}
	}
}

// deleteAgreed goes once through all that is to be deleted, and reports whether some of it has to wait.
func (q *Queue) deleteAgreed(ctx context.Context) (isWaiting bool, err error) {
	q.discardAbandoned(ctx)
	videos, err := q.Store.WaitingDeletions(ctx)
	if err != nil {
		return false, err
	}
	away := map[int64]bool{} // libraries that had a problem in this round
	for _, video := range videos {
		if ctx.Err() != nil {
			return true, ctx.Err()
		}
		isDone, err := q.deleteNext(ctx, video, away)
		if err != nil {
			return true, err
		}
		isWaiting = isWaiting || !isDone
		if isDone {
			q.crashAt("deleted")
			q.rest(ctx)
		}
	}
	if len(videos) > 0 {
		q.Changes.Shows()
		q.Changes.Setup()
	}
	isUnclear, err := q.findStopped(ctx)
	return isWaiting || isUnclear, errors.Join(err, q.deleteEmptyShows(ctx))
}

// findStopped looks at videos that waited to be fetched again when someone deleted them, and that a stop then kept. The
// question may have named old files of theirs that had come back, and with those dlish has the video. It reports
// whether some have to wait for their library.
func (q *Queue) findStopped(ctx context.Context) (isWaiting bool, err error) {
	ids, err := q.Store.StoppedMissing(ctx)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		files, err := q.Store.ListFiles(ctx, id)
		if err != nil {
			return false, err
		}
		own := slices.DeleteFunc(files, func(file store.File) bool { return file.Kind != string(filing.FileMedia) })
		fates, _, err := q.lookAt(ctx, own)
		var refused *Refusal
		if errors.As(err, &refused) {
			isWaiting = true
			continue
		}
		if err != nil {
			return false, err
		}
		if len(own) == 0 || slices.ContainsFunc(fates, func(fate filing.Fate) bool { return fate != filing.FateGoes }) {
			continue // it is missing
		}
		if err := q.Store.MarkFound(ctx, id); err != nil {
			return false, err
		}
		q.Changes.Item(id)
		q.Changes.Shows()
	}
	return isWaiting, nil
}

func (q *Queue) rest(ctx context.Context) {
	select {
	case <-ctx.Done():
	case <-time.After(q.schedule.breath):
	}
}

// deleteNext deletes one video and notes what became of it. It reports false if that has to wait. If that is because
// a library is away, Deletion says so.
func (q *Queue) deleteNext(ctx context.Context, video store.Waiting, away map[int64]bool) (isDone bool, err error) {
	if pending, err := q.Store.PendingRename(ctx, video.ItemID); err != nil || pending {
		return false, err
	}
	// Since the round began someone may have asked for it, or stopped the deleting.
	if isDoomed, err := q.Store.IsDoomed(ctx, video.ItemID); err != nil || !isDoomed {
		return err == nil, err
	}
	files, err := q.Store.ListFiles(ctx, video.ItemID)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(librariesOf(files), func(id int64) bool { return away[id] }) {
		return false, nil
	}
	outcome, err := q.deleteOne(ctx, video, files)
	var refused *Refusal
	if errors.As(err, &refused) {
		for _, id := range librariesOf(files) {
			away[id] = true
		}
		q.noteDeleteProblem(Sentence(err))
		return false, nil
	}
	if errors.Is(err, store.ErrJobOpen) || errors.Is(err, store.ErrFiling) {
		return false, nil // something else is being done with it, which ends
	}
	if err != nil {
		return false, err
	}
	if len(away) == 0 {
		q.noteDeleteProblem("")
	}
	if outcome == "" {
		return true, nil
	}
	if err := q.Store.NoteDeletion(ctx, video.ItemID, outcome); err != nil {
		return false, err
	}
	q.Changes.Item(video.ItemID)
	q.Changes.Status()
	return true, nil
}

func (q *Queue) noteDeleteProblem(problem string) {
	q.mu.Lock()
	isNews := q.deleteProblem != problem
	q.deleteProblem = problem
	q.mu.Unlock()
	if isNews {
		q.Changes.Status()
	}
}

// deleteOne looks at the files once more, since much can have happened to them after the person agreed. It returns no
// outcome if the video is not on the list any more. A *Refusal says that their library is away.
func (q *Queue) deleteOne(ctx context.Context, video store.Waiting, files []store.File) (store.Outcome, error) {
	id := video.ItemID
	item, err := q.Store.GetItem(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return store.OutcomeGone, nil
	}
	if err != nil {
		return "", err
	}
	if item.State != model.ItemDeleted {
		fates, unseen, err := q.lookAt(ctx, files)
		if err != nil {
			return "", err
		}
		q.crashAt("looked")
		why := whyStays(item.State, files, fates)
		if why == "" && !video.WithFiles && slices.Contains(fates, filing.FateGoes) {
			why = WhyMissing // it was, and nobody agreed to lose what is back
		}
		if why != "" {
			slog.Info("kept a video that was to be deleted", "item", id, "why", why, "error", unseen)
			if why == WhyUnseen {
				return store.OutcomeUnseen, nil
			}
			return store.OutcomeKept, nil
		}
		if isDeleted, outcome, err := q.buryAgreed(ctx, id); err != nil || !isDeleted {
			return outcome, err
		}
		q.crashAt("buried")
	}
	if _, err := q.removeFiles(context.WithoutCancel(ctx), id); err != nil {
		slog.Error("deleting the files of a video", "item", id, "error", err)
		return store.OutcomeStuck, nil // finishDeleting tries again
	}
	return store.OutcomeGone, nil
}

// buryAgreed marks a video as deleted if it is still on the list. An open search for subtitles is no reason to wait,
// so it ends. If what that had filed cannot be taken back, the video stays, with an outcome that says so.
func (q *Queue) buryAgreed(ctx context.Context, id int64) (isDeleted bool, outcome store.Outcome, err error) {
	isDeleted, err = q.Store.DeleteAgreed(ctx, id)
	if !errors.Is(err, store.ErrJobOpen) {
		return isDeleted, "", err
	}
	if err := q.dropSubtitles(ctx, id); errors.Is(err, store.ErrFiling) {
		return false, "", err
	} else if err != nil {
		slog.Error("kept a video whose subtitles could not be taken back", "item", id, "error", err)
		return false, store.OutcomeUnseen, nil
	}
	isDeleted, err = q.Store.DeleteAgreed(ctx, id)
	return isDeleted, "", err
}

// deleteEmptyShows deletes the own files and the folders of deleted shows that have no video left. One that fails
// is tried again with the next round.
func (q *Queue) deleteEmptyShows(ctx context.Context) error {
	q.shelves.Lock() // a video of the show may be on its way into the folder
	defer q.shelves.Unlock()
	empty, err := q.Store.EmptyShows(ctx)
	if err != nil {
		return err
	}
	for _, show := range empty {
		if err := q.deleteShowFiles(ctx, show); err != nil {
			slog.Error("deleting the files of a show", "folder", show.Folder, "error", err)
		}
	}
	return nil
}

func (q *Queue) deleteShowFiles(ctx context.Context, show store.EmptyShow) error {
	library, err := q.Store.GetLibrary(ctx, show.LibraryID)
	if err != nil {
		return err
	}
	recorded, err := q.Store.ListShowFiles(ctx, show.ShowPlace)
	if err != nil {
		return err
	}
	files := make([]filing.File, len(recorded))
	for i, file := range recorded {
		files[i] = asFiled(file)
	}
	left, err := filing.RemoveShow(library, show.Folder, files)
	if err != nil {
		return err
	}
	for _, file := range left {
		slog.Info("left a show's file that was changed", "library", library.Name, "file", file.Path)
	}
	return q.Store.ForgetShow(ctx, show.ShowPlace)
}

func (q *Queue) discardAbandoned(ctx context.Context) {
	q.mu.Lock()
	jobs := q.abandoned
	q.abandoned = nil
	q.mu.Unlock()
	for _, job := range jobs {
		q.discard(ctx, job)
	}
}

// StopDeletion keeps every video whose turn has not come, and reports on what went and what stayed. Subscriptions that
// ended stay so.
func (q *Queue) StopDeletion(ctx context.Context) error {
	if err := q.Store.StopDeletion(ctx); err != nil {
		return err
	}
	q.noteDeleteProblem("")
	q.Changes.Reload()
	q.Changes.Status()
	q.wakeDeletions() // for the own files of shows that are gone altogether
	return nil
}

// ForgetDeletion drops the report on a finished deletion, once a person has read it.
func (q *Queue) ForgetDeletion(ctx context.Context) error {
	if err := q.Store.ForgetDeletion(ctx); err != nil {
		return fmt.Errorf("clearing the report: %w", err)
	}
	q.Changes.Status()
	return nil
}
