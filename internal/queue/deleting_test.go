package queue

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const showFolder = "Films [" + filmsID + "]"

// showWorld is a world whose library files whole shows, with a picture for each channel, and little patience.
func showWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.asShows()
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	return w
}

// asShows prepares a queue that was just opened.
func (w *world) asShows() {
	w.noFeed()
	w.queue.schedule.breath = time.Millisecond
	w.queue.readPicture = func(context.Context, string) ([]byte, error) { return []byte("\x89PNG\x0d\x0a\x1a\x0a and more"), nil }
}

// channel lists videos on the test channel, the first the newest, and returns its link.
func (w *world) channel(names ...string) string {
	var entries []any
	for i, name := range names {
		entries = append(entries, w.filmsVideo(name, time.Now().AddDate(0, 0, -i)))
	}
	return w.fake.List("www.youtube.com", filmsID, entries, map[string]any{"id": filmsID, "channel_id": filmsID, "channel": "Films",
		"thumbnails": []any{map[string]any{"id": "avatar_uncropped", "url": "https://i.test/avatar"}}})
}

func (w *world) plan(scope store.Scope) DeletePlan {
	w.t.Helper()
	plan, err := w.queue.PlanDeletion(w.t.Context(), scope)
	w.must(err)
	return plan
}

func shownAs(videos []DoomedVideo) (shown []Shown) {
	for _, video := range videos {
		shown = append(shown, Shown{video.ItemID, video.Key, video.HasFiles})
	}
	return shown
}

// yesTo is the answer of someone who reads the question and ticks nothing.
func yesTo(plan DeletePlan) Agreement {
	agreed := Agreement{Goes: shownAs(plan.Goes), Stays: shownAs(plan.Choose)}
	for _, video := range plan.Stays {
		agreed.Stays = append(agreed.Stays, Shown{ItemID: video.ItemID, Key: video.Key})
	}
	return agreed
}

// untilDeleted waits until nothing is left to do, and returns the report.
func (w *world) untilDeleted() (report store.Deletion) {
	w.t.Helper()
	w.until("the deleting to end", func() bool {
		var err error
		report, _, err = w.queue.Deletion(w.t.Context())
		return err == nil && report.Waiting == 0
	})
	return report
}

func (w *world) state(id int64) model.ItemState {
	w.t.Helper()
	item, err := w.store.GetItem(w.t.Context(), id)
	w.must(err)
	return item.State
}

func (w *world) isThere(name string) bool {
	_, err := os.Stat(filepath.Join(w.library.Path, name))
	return err == nil
}

func titles(videos []DoomedVideo) (got []string) {
	for _, video := range videos {
		got = append(got, video.Title)
	}
	slices.Sort(got)
	return got
}

func TestDeleteShow(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b", "c"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b", "c")
	if !w.isThere(showFolder+"/tvshow.nfo") || !w.isThere(showFolder+"/poster.png") {
		t.Fatalf("on disk: %q", w.tree())
	}
	scope := store.Scope{Shows: []int64{show.ID}}
	plan := w.plan(scope)
	if len(plan.Goes) != 3 || plan.Goes[0].Bytes == 0 || len(plan.Choose)+len(plan.Stays)+len(plan.LeftFiles) != 0 || plan.IsUnsure {
		t.Errorf("plan: %+v", plan)
	}
	if len(plan.ShowFiles) != 2 || !plan.ShowFiles[0].Goes || !plan.ShowFiles[1].Goes {
		t.Errorf("the show's own files: %+v", plan.ShowFiles)
	}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
	if w.show(show.ID).Subscribed {
		t.Error("the subscription goes on")
	}
	if report := w.untilDeleted(); report != (store.Deletion{}) {
		t.Errorf("report: %+v", report)
	}
	w.until("the show's folder to go", func() bool { return !w.isThere(showFolder) })
	if tree := w.tree(); len(tree) != 0 {
		t.Errorf("on disk: %q", tree)
	}
	if _, err := w.queue.PlanDeletion(t.Context(), scope); !isKnown(err) {
		t.Errorf("a second time: %v", err)
	}

	// It can come back. Its deleted videos stay out until someone asks for them.
	again, tally := w.addShow(w.channel("new", "a", "b", "c"), Pick{What: PickAll}, true)
	if len(tally.Added) != 1 || tally.Removed != 3 {
		t.Errorf("added again: %+v", tally)
	}
	w.untilHave(again, "new")
	_, tally = w.addShow(w.channel("new", "a", "b", "c"), Pick{What: PickAll, Again: true}, true)
	if len(tally.Added) != 3 {
		t.Errorf("asked for the deleted ones: %+v", tally)
	}
	w.untilHave(again, "a", "b", "c", "new")
	if !w.isThere(showFolder + "/tvshow.nfo") {
		t.Errorf("on disk: %q", w.tree())
	}
}

// What dlish did not write, or someone changed, stays with everything it belongs to.
func TestDeleteShowLeavesWhatIsNotDlishs(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	mine := filepath.Join(w.library.Path, showFolder, "tvshow.nfo")
	w.must(os.MkdirAll(filepath.Dir(mine), 0o755))
	w.must(os.WriteFile(mine, []byte("<tvshow><plot>Mine</plot></tvshow>"), 0o644))
	show, tally := w.addShow(w.channel("a", "b", "c"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b", "c")
	fileOf := func(id int64, kind filing.FileKind) string {
		files, err := w.store.ListFiles(t.Context(), id)
		w.must(err)
		return filepath.Join(w.library.Path, files[slices.IndexFunc(files, func(file store.File) bool { return file.Kind == string(kind) })].Path)
	}
	changed, moved, noted := tally.Added[0], tally.Added[1], tally.Added[2]
	w.must(os.WriteFile(fileOf(changed, filing.FileMedia), []byte("a better copy"), 0o644))
	w.must(os.Rename(fileOf(moved, filing.FileMedia), filepath.Join(w.dir, "elsewhere.mkv")))
	w.must(os.WriteFile(fileOf(noted, filing.FileNFO), []byte("my own words about it"), 0o644))

	doom, err := w.store.FindDoom(t.Context(), store.Scope{Shows: []int64{show.ID}})
	w.must(err)
	scope := store.Scope{Places: doom.Places} // as from its page
	plan := w.plan(scope)
	why := map[int64]Why{}
	for _, video := range plan.Stays {
		why[video.ItemID] = video.Why
	}
	if len(plan.Goes) != 1 || plan.Goes[0].ItemID != noted || why[changed] != WhyChanged || why[moved] != WhyMissing {
		t.Errorf("goes %+v, stays %v", plan.Goes, why)
	}
	if !slices.Equal(plan.LeftFiles, []string{fileOf(noted, filing.FileNFO)}) {
		t.Errorf("files left: %q", plan.LeftFiles)
	}
	for _, file := range plan.ShowFiles {
		if file.Goes != (file.Path != mine) {
			t.Errorf("%+v", file)
		}
	}
	left := []string{mine, fileOf(noted, filing.FileNFO), fileOf(changed, filing.FileMedia), fileOf(changed, filing.FileNFO)}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
	w.untilDeleted()
	w.until("the last file to go", func() bool { return w.state(noted) == model.ItemDeleted })
	for _, name := range left {
		if _, err := os.Stat(name); err != nil {
			t.Errorf("gone: %v", err)
		}
	}
	if w.state(changed) != model.ItemHave || w.state(moved) != model.ItemHave || !w.isThere(showFolder+"/poster.png") {
		t.Errorf("%s, %s; on disk %q", w.state(changed), w.state(moved), w.tree())
	}
}

// The answer holds for what was shown and for nothing else.
func TestDeletionIsWhatWasShown(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, tally := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	scope := store.Scope{Shows: []int64{show.ID}}
	shown := yesTo(w.plan(scope))
	refuse := func(name string, agreed Agreement) {
		t.Helper()
		if err := w.queue.StartDeletion(t.Context(), scope, agreed); !errors.Is(err, ErrNotAgreed) {
			t.Errorf("%s: %v", name, err)
		}
		if !w.show(show.ID).Subscribed || w.untilDeleted().Total != 0 || len(w.ids(show, model.ItemHave)) != 2 {
			t.Errorf("%s: something was done all the same", name)
		}
	}
	refuse("one was not shown", Agreement{Goes: shown.Goes[:1]})
	w.must(w.stop())
	w.open(w.dir)
	w.asShows()
	_, _ = w.addShow(w.fake.List("www.youtube.com", "PL1", []any{w.filmsVideo("a", time.Now())}, map[string]any{"title": "Mix"}), Pick{What: PickAll}, true)
	refuse("another show came to want one", shown)
	plan := w.plan(scope)
	if len(plan.Choose) != 1 || !slices.Equal(plan.Choose[0].WantedBy, []string{"Mix"}) || len(plan.Goes) != 1 {
		t.Fatalf("plan: %+v", plan)
	}
	w.start()
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan))) // without a tick
	w.untilDeleted()
	if left := w.ids(show, model.ItemHave); !slices.Equal(left, []string{"a"}) || !w.isThere(showFolder+"/tvshow.nfo") {
		t.Errorf("left %q; on disk %q", left, w.tree())
	}
	// Ticked, it goes too.
	scope = store.Scope{Items: tally.Added}
	plan = w.plan(scope)
	if len(plan.Choose) != 1 {
		t.Fatalf("plan: %+v", plan)
	}
	w.must(w.queue.StartDeletion(t.Context(), scope, Agreement{Ticked: shownAs(plan.Choose)}))
	w.untilDeleted()
	if left := w.ids(show, model.ItemHave); len(left) != 0 {
		t.Errorf("left %q", left)
	}
}

func TestDeleteShowThatIsDownloading(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	slow := w.filmsVideo("slow", time.Now())
	w.fake.OnDownload("slow", `echo partial > media.part; `+waitFor("never"))
	link := w.films(slow, w.filmsVideo("b", time.Now().AddDate(0, 0, -1)), w.filmsVideo("c", time.Now().AddDate(0, 0, -2)))
	show, tally := w.addShow(link, Pick{What: PickAll}, true)
	w.start()
	w.until("a download to run", func() bool {
		jobs, err := w.store.ListJobs(t.Context(), 9, model.JobRunning)
		w.must(err)
		return len(jobs) == 1 && len(w.tree()) > 0
	})
	scope := store.Scope{Shows: []int64{show.ID}}
	plan := w.plan(scope)
	if len(plan.Goes) != 3 || !plan.Goes[0].IsQueued || plan.Goes[0].Bytes != 0 {
		t.Errorf("plan: %+v", plan.Goes)
	}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
	for _, id := range tally.Added {
		if state := w.state(id); state != model.ItemDeleted {
			t.Errorf("item %d is %s", id, state)
		}
	}
	w.until("what it downloaded to go", func() bool { return len(w.tree()) == 0 })
	if open, err := w.store.ListJobs(t.Context(), 9, model.JobQueued, model.JobRunning, model.JobWaiting); err != nil || len(open) != 0 {
		t.Errorf("still in the queue: %+v, %v", open, err)
	}
}

func TestDeletionWaitsForTheDisk(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, tally := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	w.open(w.dir)
	w.asShows()
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	content, err := os.ReadFile(marker)
	w.must(err)
	scope := store.Scope{Shows: []int64{show.ID}}
	shown := yesTo(w.plan(scope))

	w.must(os.Remove(marker))
	if _, err := w.queue.PlanDeletion(t.Context(), scope); !isKnown(err) || !strings.Contains(err.Error(), "Nothing was deleted") {
		t.Errorf("a plan with the disk away: %v", err)
	}
	if err := w.queue.StartDeletion(t.Context(), scope, shown); !isKnown(err) || !w.show(show.ID).Subscribed {
		t.Errorf("begun with the disk away: %v", err)
	}
	// The disk goes after the answer, and dlish stops too.
	w.must(os.WriteFile(marker, content, 0o644))
	w.must(w.queue.StartDeletion(t.Context(), scope, shown))
	w.must(os.Remove(marker))
	w.start()
	w.until("it to say why it waits", func() bool {
		report, problem, err := w.queue.Deletion(t.Context())
		return err == nil && report.Waiting == 2 && problem != ""
	})
	if w.state(tally.Added[0]) != model.ItemHave || !w.isThere(showFolder+"/tvshow.nfo") {
		t.Errorf("something went: %q", w.tree())
	}
	w.must(os.WriteFile(marker, content, 0o644))
	w.untilDeleted()
	w.until("the show's folder to go", func() bool { return !w.isThere(showFolder) })
}

// dlish can stop between two videos. Nothing is lost, and nothing is asked again.
func TestDeletionGoesOnAfterARestart(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b", "c"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b", "c")
	w.must(w.stop())
	w.open(w.dir)
	w.asShows()
	ctx, cancel := context.WithCancel(t.Context())
	w.queue.crashAt = func(stage string) {
		if stage == "deleted" {
			cancel()
		}
	}
	scope := store.Scope{Shows: []int64{show.ID}}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(w.plan(scope))))
	if _, err := w.queue.deleteAgreed(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("it was not interrupted: %v", err)
	}
	if report, _, err := w.queue.Deletion(t.Context()); err != nil || report.Total != 3 || report.Waiting != 2 {
		t.Errorf("report: %+v, %v", report, err)
	}
	w.open(w.dir)
	w.asShows()
	w.start()
	w.untilDeleted()
	w.until("the show's folder to go", func() bool { return !w.isThere(showFolder) })
}

// Much can happen to a file between the answer and its turn.
func TestDeletionLooksAgain(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, tally := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	w.open(w.dir)
	w.asShows()
	scope := store.Scope{Shows: []int64{show.ID}}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(w.plan(scope))))
	files, err := w.store.ListFiles(t.Context(), tally.Added[0])
	w.must(err)
	at := slices.IndexFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileMedia) })
	w.must(os.WriteFile(filepath.Join(w.library.Path, files[at].Path), []byte("a better copy"), 0o644))
	w.start()
	if report := w.untilDeleted(); report != (store.Deletion{Total: 2, Kept: 1}) {
		t.Errorf("report: %+v", report)
	}
	if w.state(tally.Added[0]) != model.ItemHave || !w.isThere(files[at].Path) || !w.isThere(showFolder+"/tvshow.nfo") {
		t.Errorf("on disk: %q", w.tree())
	}
	w.must(w.queue.ForgetDeletion(t.Context()))
	if report := w.untilDeleted(); report.Total != 0 {
		t.Errorf("still reported: %+v", report)
	}
}

func TestDeleteAFewVideos(t *testing.T) {
	t.Parallel()
	w := showWorld(t)
	show, tally := w.addShow(w.channel("a", "b", "c"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b", "c")
	scope := store.Scope{Items: tally.Added[:2]}
	plan := w.plan(scope)
	if len(plan.ShowFiles)+len(plan.Shows) != 0 || !slices.Equal(titles(plan.Goes), []string{"Video a", "Video b"}) {
		t.Errorf("plan: %+v", plan)
	}
	if err := w.queue.StartDeletion(t.Context(), scope, Agreement{Stays: shownAs(plan.Goes)}); err == nil {
		t.Error("nothing was chosen, and it began")
	}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
	w.untilDeleted()
	if left := w.ids(show, model.ItemHave); len(left) != 1 || !w.show(show.ID).Subscribed || !w.isThere(showFolder+"/tvshow.nfo") || !w.isThere(showFolder+"/poster.png") {
		t.Errorf("left %q; on disk %q", left, w.tree())
	}
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.until("the check to end", func() bool { return !w.queue.IsChecking(show.ID) })
	if left := w.ids(show, model.ItemDeleted); len(left) != 2 {
		t.Errorf("a check fetched them again: %q are deleted", left)
	}
}

// Deleting looks at the disk before each video. A look that meets another must not take the disk for dead.
func TestChecksOfOneDiskWaitForEachOther(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var checks sync.WaitGroup
	for range 50 {
		checks.Go(func() {
			if problem := w.queue.checkLibrary(w.library, false).Problem; problem != "" {
				t.Error(problem)
			}
		})
	}
	checks.Wait()
	w.queue.health.checking = map[int64]*libraryCheck{w.library.ID: {done: make(chan struct{}), isLate: true}}
	began := time.Now()
	if w.queue.checkLibrary(w.library, false).Problem == "" || time.Since(began) > healthWait/2 {
		t.Error("it waited for a disk that is known not to answer")
	}
}

func TestDeleteShowKeepsArchivedUnlessTicked(t *testing.T) {
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	scope := store.Scope{Shows: []int64{show.ID}}
	before := w.plan(scope)
	id := before.Goes[0].ItemID
	yes := true
	_, err := w.store.Sort(t.Context(), store.SortChange{ItemIDs: []int64{id}, Archived: &yes})
	w.must(err)
	plan := w.plan(scope)
	if len(plan.Choose) != 1 || plan.Choose[0].ItemID != id || len(plan.Goes) != 1 {
		t.Fatal(plan)
	}
	if err = w.queue.StartDeletion(t.Context(), scope, yesTo(before)); !errors.Is(err, ErrNotAgreed) {
		t.Fatal(err)
	}
	w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
	w.untilDeleted()
	if w.state(id) != model.ItemHave {
		t.Fatal("lost archived video")
	}
}
