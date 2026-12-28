package queue

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// What happens between a yes and a video's turn.

// restart opens the database again as after a stop, with a queue that does not run yet.
func (w *world) restart() {
	w.t.Helper()
	if w.stop != nil {
		w.must(w.stop())
	}
	w.open(w.dir)
	w.asShows()
}

// filed is a show with videos on disk, and a queue that does not run.
func filed(t *testing.T, names ...string) (w *world, show store.Show, ids []int64) {
	t.Helper()
	w = showWorld(t)
	show, tally := w.addShow(w.channel(names...), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, names...)
	w.restart()
	return w, show, tally.Added
}

// apart is filed with a folder for each video, by its ID.
func apart(t *testing.T, names ...string) (w *world, show store.Show, ids []int64) {
	t.Helper()
	return newWorld(t).fileApart(names...)
}

func (w *world) fileApart(names ...string) (*world, store.Show, []int64) {
	w.t.Helper()
	w.asShows()
	w.library.Template = "{id}/{title} [{id}]"
	w.must(w.store.UpdateLibrary(w.t.Context(), w.library))
	show, tally := w.addShow(w.channel(names...), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, names...)
	w.restart()
	return w, show, tally.Added
}

func (w *world) delete(scope store.Scope) {
	w.t.Helper()
	w.must(w.queue.StartDeletion(w.t.Context(), scope, yesTo(w.plan(scope))))
}

// media is where the video of an item is on disk.
func (w *world) media(id int64) string {
	w.t.Helper()
	files, err := w.store.ListFiles(w.t.Context(), id)
	w.must(err)
	at := slices.IndexFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileMedia) })
	if at < 0 {
		w.t.Fatalf("item %d has no video on record", id)
	}
	return filepath.Join(w.library.Path, files[at].Path)
}

// at does something once, when the queue comes to a stage.
func (w *world) at(stage string, do func()) {
	isDone := false
	w.queue.crashAt = func(now string) {
		if now == stage && !isDone {
			isDone = true
			do()
		}
	}
}

func TestShowAddedAgainStays(t *testing.T) {
	t.Parallel()
	w, show, _ := filed(t, "a", "b", "c")
	w.delete(store.Scope{Shows: []int64{show.ID}})
	_, tally := w.addShow(w.channel("a", "b", "c"), Pick{What: PickAll, Again: true}, true)
	if tally.Have != 3 {
		t.Errorf("told %+v", tally)
	}
	w.start()
	w.untilDeleted()
	w.untilHealthy()
	if have := w.ids(show, model.ItemHave); len(have) != 3 || !w.isThere(showFolder+"/tvshow.nfo") {
		t.Errorf("has %q; on disk %q", have, w.tree())
	}
}

// Someone asks for a video at each moment of its deletion. They always end up with it.
func TestVideoAskedForAgainWhileItIsDeleted(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		stage string
		isNew bool // it has to be fetched again
	}{
		"before its turn":           {"", false},
		"after a look at its files": {"looked", false},
		"while its files go":        {"buried", true},
		"after they are gone":       {"deleted", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, show, ids := filed(t, "a", "b")
			w.delete(store.Scope{Items: ids})
			video := w.media(ids[0])
			var answer store.Item
			ask := func() {
				if test.stage == "buried" {
					w.must(os.Remove(video))
				}
				answer = w.again(w.filmsVideo("a", time.Now()))
			}
			if test.stage == "" {
				ask()
			}
			w.at(test.stage, ask)
			w.start()
			w.until("the other one to go", func() bool { return w.state(ids[1]) == model.ItemDeleted })
			w.untilHave(show, "a")
			w.untilDeleted()
			if _, err := os.Stat(w.media(ids[0])); err != nil {
				t.Error(err)
			}
			if want := map[bool]model.ItemState{true: model.ItemWanted, false: model.ItemHave}[test.isNew]; answer.State != want {
				t.Errorf("told that it is %s, want %s", answer.State, want)
			}
		})
	}
}

// A folder that leads out of the library holds up only the video in it.
func TestDeletionPassesOverWhatItCannotSee(t *testing.T) {
	t.Parallel()
	w, show, ids := apart(t, "a", "b", "c")
	scope := store.Scope{Shows: []int64{show.ID}}
	folder, elsewhere := filepath.Join(w.library.Path, "a"), filepath.Join(w.dir, "elsewhere")
	lose := func() {
		w.must(os.Rename(folder, elsewhere))
		w.must(os.Symlink(elsewhere, folder))
	}
	lose()
	plan := w.plan(scope)
	if len(plan.Goes) != 2 || len(plan.Stays) != 1 || plan.Stays[0].ItemID != ids[0] || plan.Stays[0].Why != WhyUnseen {
		t.Errorf("plan: %+v", plan)
	}
	w.must(os.Remove(folder))
	w.must(os.Rename(elsewhere, folder))

	w.delete(scope)
	lose()
	w.start()
	if report := w.untilDeleted(); report != (store.Deletion{Total: 3, Unseen: 1}) {
		t.Errorf("report: %+v", report)
	}
	if w.state(ids[0]) != model.ItemHave || w.state(ids[1]) != model.ItemDeleted || w.state(ids[2]) != model.ItemDeleted {
		t.Errorf("%s, %s, %s", w.state(ids[0]), w.state(ids[1]), w.state(ids[2]))
	}
	w.must(w.queue.ForgetDeletion(t.Context()))
	if report := w.untilDeleted(); report.Total != 0 {
		t.Errorf("still reported: %+v", report)
	}
}

// The same of a whole show's folder. The question still comes, and names the show's files as staying.
func TestQuestionAboutAShowItCannotSee(t *testing.T) {
	t.Parallel()
	w, show, _ := filed(t, "a")
	folder, elsewhere := filepath.Join(w.library.Path, showFolder), filepath.Join(w.dir, "elsewhere")
	w.must(os.Rename(folder, elsewhere))
	w.must(os.Symlink(elsewhere, folder))
	plan := w.plan(store.Scope{Shows: []int64{show.ID}})
	if len(plan.Stays) != 1 || len(plan.ShowFiles) != 2 || plan.ShowFiles[0].Goes || plan.ShowFiles[1].Goes {
		t.Errorf("plan: %+v", plan)
	}
}

// A video was lost and waits to be fetched again. Then its old files turn up.
func TestOldFilesOfAQueuedVideo(t *testing.T) {
	t.Parallel()
	for name, isShown := range map[string]bool{"before the question": true, "after the question": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _, ids := apart(t, "a")
			folder, elsewhere := filepath.Join(w.library.Path, "a"), filepath.Join(w.dir, "elsewhere")
			w.must(os.Rename(folder, elsewhere))
			if item := w.again(w.filmsVideo("a", time.Now())); item.State != model.ItemWanted {
				t.Fatalf("it is %s", item.State)
			}
			back := func() { w.must(os.Rename(elsewhere, folder)) }
			if isShown {
				back()
			}
			scope := store.Scope{Items: ids}
			plan := w.plan(scope)
			if len(plan.Goes) != 1 || !plan.Goes[0].IsQueued || plan.Goes[0].HasFiles != isShown || (plan.Goes[0].Bytes > 0) != isShown {
				t.Errorf("plan: %+v", plan)
			}
			w.must(w.queue.StartDeletion(t.Context(), scope, yesTo(plan)))
			if !isShown {
				back()
			}
			w.start()
			w.untilDeleted()
			w.until("it to be deleted", func() bool { return w.state(ids[0]) == model.ItemDeleted })
			w.must(w.stop())
			w.must(w.queue.finishDeleting(t.Context())) // as every hour
			if w.isThere("a") == isShown {
				t.Errorf("on disk: %q", w.tree())
			}
		})
	}
}

// A lost video that nobody asked for again was shown without files too.
func TestFilesThatComeBackAfterTheYesStay(t *testing.T) {
	t.Parallel()
	w, _, ids := apart(t, "a")
	folder, elsewhere := filepath.Join(w.library.Path, "a"), filepath.Join(w.dir, "elsewhere")
	w.must(os.Rename(folder, elsewhere))
	w.must(w.store.MarkMissing(t.Context(), ids[0]))
	w.delete(store.Scope{Items: ids})
	w.must(os.Rename(elsewhere, folder))
	w.start()
	if report := w.untilDeleted(); report != (store.Deletion{Total: 1, Kept: 1}) || len(w.tree()) == 0 {
		t.Errorf("report: %+v; on disk %q", report, w.tree())
	}
}

func TestAgreementNamesVideos(t *testing.T) {
	video := store.Candidate{Spare: store.Spare{ItemID: 7}, Key: "youtube old", State: model.ItemHave, IsRecorded: true}
	doom := store.Doom{Videos: []store.Candidate{video}}
	shown := Shown{7, "youtube old", true}
	for name, test := range map[string]struct {
		agreed Agreement
		isYes  bool
	}{
		"the same":                         {Agreement{Goes: []Shown{shown}}, true},
		"another one has its ID":           {Agreement{Goes: []Shown{{7, "youtube new", true}}}, false},
		"another one, ticked":              {Agreement{Ticked: []Shown{{7, "youtube new", true}}}, false},
		"another one that was to stay":     {Agreement{Stays: []Shown{{7, "youtube new", true}}}, false},
		"it has come in since":             {Agreement{Goes: []Shown{{7, "youtube old", false}}}, false},
		"it stays":                         {Agreement{Stays: []Shown{shown}}, true},
		"it was not shown":                 {Agreement{}, false},
		"it was ticked, and is wanted now": {Agreement{Ticked: []Shown{shown}}, true},
	} {
		if _, err := test.agreed.choose(doom); (err == nil) != test.isYes {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Someone deletes a video by its own button in the moment before its turn.
func TestDeletionPassesOverWhatIsGoneAlready(t *testing.T) {
	t.Parallel()
	w, _, ids := filed(t, "a", "b")
	w.delete(store.Scope{Items: ids})
	w.at("looked", func() {
		_, err := w.queue.Delete(t.Context(), ids[0])
		w.must(err)
	})
	if isWaiting, err := w.queue.deleteAgreed(t.Context()); err != nil || isWaiting {
		t.Errorf("waits: %v, %v", isWaiting, err)
	}
	if report := w.untilDeleted(); report.Total != 0 || w.state(ids[1]) != model.ItemDeleted {
		t.Errorf("report: %+v; the other is %s", report, w.state(ids[1]))
	}
}

func TestStopDeleting(t *testing.T) {
	t.Parallel()
	for stage, wentOn := range map[string]bool{"deleted": false, "looked": false, "buried": true} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			w, show, _ := filed(t, "a", "b", "c")
			w.delete(store.Scope{Shows: []int64{show.ID}})
			w.at(stage, func() { w.must(w.queue.StopDeletion(t.Context())) })
			_, err := w.queue.deleteAgreed(t.Context())
			w.must(err)
			gone := map[bool]int{true: 1, false: 0}[wentOn || stage == "deleted"]
			w.restart()
			w.start()
			w.untilHealthy()
			time.Sleep(50 * time.Millisecond) // enough for several videos
			report := w.untilDeleted()
			if report != (store.Deletion{Total: 3, Stopped: 3 - gone}) || len(w.ids(show, model.ItemHave)) != 3-gone {
				t.Errorf("report: %+v; left %q", report, w.ids(show, model.ItemHave))
			}
			ended, err := w.store.EndedShows(t.Context())
			w.must(err)
			if w.show(show.ID).Subscribed || !slices.Equal(ended, []string{"Films"}) || !w.isThere(showFolder+"/tvshow.nfo") {
				t.Errorf("ended %q; on disk %q", ended, w.tree())
			}
		})
	}
}

// The regular look at the disk runs just when someone deletes. Their deleting waits for it, and does not take the
// disk for dead.
func TestDeletingDuringTheRegularCheckOfTheDisk(t *testing.T) {
	t.Parallel()
	w, _, ids := filed(t, "a", "b")
	during := func(name string, do func() error) {
		t.Helper()
		check := &libraryCheck{done: make(chan struct{})}
		if other, _ := w.queue.beginCheck(w.library.ID, check); other != nil {
			t.Fatal("another check runs")
		}
		answer := make(chan error, 1)
		go func() { answer <- do() }()
		select {
		case err := <-answer:
			t.Errorf("%s did not wait for the check: %v", name, err)
			answer <- err
		case <-time.After(100 * time.Millisecond):
		}
		w.queue.health.mu.Lock()
		delete(w.queue.health.checking, w.library.ID)
		w.queue.health.mu.Unlock()
		close(check.done)
		w.must(<-answer)
	}
	during("deleting one", func() error {
		_, err := w.queue.Delete(t.Context(), ids[0])
		return err
	})
	scope := store.Scope{Items: ids[1:]}
	var plan DeletePlan
	during("the question", func() (err error) {
		plan, err = w.queue.PlanDeletion(t.Context(), scope)
		return err
	})
	during("the yes", func() error { return w.queue.StartDeletion(t.Context(), scope, yesTo(plan)) })
	during("the deleting itself", func() error {
		_, err := w.queue.deleteAgreed(t.Context())
		return err
	})
	if w.state(ids[0]) != model.ItemDeleted || w.state(ids[1]) != model.ItemDeleted || len(w.tree()) != 2 { // the show has its own two files
		t.Errorf("%s, %s; on disk %q", w.state(ids[0]), w.state(ids[1]), w.tree())
	}
}

// A lost video waits to be fetched again when its old files turn up. Someone deletes it, and stops that.
func TestStopFindsOldFiles(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(w *world, video string)
		want   model.ItemState
	}{
		"they are there":        {func(*world, string) {}, model.ItemHave},
		"the video is not":      {func(w *world, video string) { w.must(os.Remove(video)) }, model.ItemMissing},
		"the video was changed": {func(w *world, video string) { w.must(os.WriteFile(video, []byte("other"), 0o644)) }, model.ItemMissing},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, _, ids := apart(t, "a")
			folder, elsewhere := filepath.Join(w.library.Path, "a"), filepath.Join(w.dir, "elsewhere")
			w.must(os.Rename(folder, elsewhere))
			if item := w.again(w.filmsVideo("a", time.Now())); item.State != model.ItemWanted {
				t.Fatalf("it is %s", item.State)
			}
			w.must(os.Rename(elsewhere, folder))
			w.delete(store.Scope{Items: ids})
			w.must(w.queue.StopDeletion(t.Context()))
			test.change(w, w.media(ids[0]))

			// The disk is away at first.
			marker := filepath.Join(w.library.Path, filing.MarkerName)
			w.must(os.Rename(marker, marker+".away"))
			if isWaiting, err := w.queue.deleteAgreed(t.Context()); err != nil || !isWaiting || w.state(ids[0]) != model.ItemMissing {
				t.Errorf("without the disk: waits %v, %v; it is %s", isWaiting, err, w.state(ids[0]))
			}
			w.must(os.Rename(marker+".away", marker))
			w.restart()
			if isWaiting, err := w.queue.deleteAgreed(t.Context()); err != nil || isWaiting {
				t.Errorf("waits %v, %v", isWaiting, err)
			}
			if got := w.state(ids[0]); got != test.want {
				t.Errorf("it is %s, want %s", got, test.want)
			}
		})
	}
}
