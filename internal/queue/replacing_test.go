package queue

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// A video that was deleted is fetched again into another folder, while files of the first copy are still there.

const oldFolder, newFolder = "a", "new"

// The fake downloader gives successive copies the same size. Date the first download
// before filing so that both its record and the disk distinguish it from the next.
func (w *world) dateDownload(then time.Time) {
	w.at("downloaded", func() { w.dateStaged(then, then) })
}

func (w *world) dateStaged(video, sidecar time.Time) {
	err := filepath.WalkDir(filepath.Join(w.library.Path, ".dlish"), func(name string, entry os.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() {
			return err
		}
		stamp := sidecar
		if filepath.Ext(name) == ".mkv" {
			stamp = video
		}
		return os.Chtimes(name, stamp, stamp)
	})
	if err != nil {
		w.t.Error(err)
	}
}

func olderCopy(t *testing.T) (*world, store.Show, []int64) {
	t.Helper()
	w := newWorld(t)
	w.dateDownload(time.Now().Add(-time.Hour))
	return w.fileApart("a")
}

// elsewhere has the library file from now on in another folder.
func (w *world) elsewhere() {
	w.t.Helper()
	w.library.Template = newFolder + "/{title} [{id}]"
	w.must(w.store.UpdateLibrary(w.t.Context(), w.library))
}

// lock keeps files in a folder from being deleted, until the returned function is called.
func (w *world) lock(folder string) (unlock func()) {
	w.t.Helper()
	if os.Geteuid() == 0 {
		w.t.Skip("nothing stops root from deleting")
	}
	name := filepath.Join(w.library.Path, folder)
	w.must(os.Chmod(name, 0o555))
	unlock = func() { _ = os.Chmod(name, 0o755) }
	w.t.Cleanup(unlock)
	return unlock
}

// under returns what is on disk in a folder of the library.
func (w *world) under(folder string) []string {
	w.t.Helper()
	return slices.DeleteFunc(w.tree(), func(name string) bool { return !strings.HasPrefix(name, folder+"/") })
}

// untilReplaced waits until nothing of an earlier copy is on record, which comes after its files are gone.
func (w *world) untilReplaced(id int64) {
	w.t.Helper()
	w.until("the first copy to go", func() bool {
		files, err := w.store.FilesToRemove(w.t.Context(), id)
		return err == nil && len(files) == 0
	})
}

func (w *world) wantOld(id int64, want int) {
	w.t.Helper()
	files, err := w.store.FilesToRemove(w.t.Context(), id)
	if err != nil || len(files) != want {
		w.t.Errorf("%d files on record that are to go, %v; want %d", len(files), err, want)
	}
}

// wantOneCopy checks that the new copy is whole and on record, and nothing else is on disk.
func (w *world) wantOneCopy(id int64) {
	w.t.Helper()
	files, err := w.store.ListFiles(w.t.Context(), id)
	w.must(err)
	var recorded []string
	for _, file := range files {
		recorded = append(recorded, file.Path)
	}
	if tree := w.tree(); len(recorded) == 0 || !slices.Equal(tree, recorded) || len(w.under(newFolder)) != len(tree) {
		w.t.Errorf("on disk %q, on record %q", tree, recorded)
	}
	w.wantOld(id, 0)
}

func TestAskedForAgainBeforeItsFilesAreGone(t *testing.T) {
	t.Parallel()
	w, show, ids := olderCopy(t)
	w.elsewhere()
	w.delete(store.Scope{Items: ids})
	w.at("buried", func() { w.again(w.filmsVideo("a", time.Now())) })
	_, err := w.queue.deleteAgreed(t.Context())
	w.must(err)
	if len(w.under(oldFolder)) == 0 {
		t.Fatal("its files went although it is wanted, so this tests nothing")
	}
	w.start()
	w.untilHave(show, "a")
	w.untilReplaced(ids[0])
	w.must(w.stop())
	w.wantOneCopy(ids[0])
	if w.isThere(oldFolder) {
		t.Error("its folder is still there")
	}
}

// Its files could not be deleted, and still cannot when the new copy comes. They go once they can.
func TestAskedForAgainAfterItsFilesStayed(t *testing.T) {
	t.Parallel()
	for name, remove := range map[string]func(*world, int64){
		"deleted among many": func(w *world, id int64) {
			w.delete(store.Scope{Items: []int64{id}})
			_, err := w.queue.deleteAgreed(w.t.Context())
			w.must(err)
		},
		"deleted by its button": func(w *world, id int64) {
			if deleted, err := w.queue.Delete(w.t.Context(), id); err != nil || deleted.Problem == "" {
				w.t.Fatalf("%+v, %v", deleted, err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, show, ids := olderCopy(t)
			first := w.under(oldFolder)
			unlock := w.lock(oldFolder)
			remove(w, ids[0])
			w.elsewhere()
			w.again(w.filmsVideo("a", time.Now()))
			w.start()
			w.untilHave(show, "a")
			w.must(w.stop())
			w.queue.tidy(t.Context(), true)
			if got := w.under(oldFolder); !slices.Equal(got, first) {
				t.Errorf("of the first copy there is %q", got)
			}
			w.wantOld(ids[0], len(first))
			// They count neither as the video's nor as another video.
			files, err := w.store.ListFiles(t.Context(), ids[0])
			w.must(err)
			if slices.ContainsFunc(files, func(file store.File) bool { return !strings.HasPrefix(file.Path, newFolder+"/") }) {
				t.Errorf("shown as its files: %+v", files)
			}

			unlock()
			w.queue.tidy(t.Context(), true)
			w.wantOneCopy(ids[0])
		})
	}
}

// Both copies wait to be deleted if the new one is deleted as well.
func TestDeletedAgainWithAnEarlierCopy(t *testing.T) {
	t.Parallel()
	w, show, ids := olderCopy(t)
	unlock := w.lock(oldFolder)
	if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	w.elsewhere()
	w.again(w.filmsVideo("a", time.Now()))
	w.start()
	w.untilHave(show, "a")
	w.must(w.stop())
	unlock()
	if deleted, err := w.queue.Delete(t.Context(), ids[0]); err != nil || deleted.Problem != "" || len(w.tree()) != 0 {
		t.Errorf("%+v, %v; on disk %q", deleted, err, w.tree())
	}
	w.wantOld(ids[0], 0)
}

func TestKilledBeforeTheEarlierCopyIsGone(t *testing.T) {
	t.Parallel()
	for at, isFiled := range map[string]bool{"journal 1": false, "filed 1": false, "completed 1": true} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			w, show, ids := olderCopy(t)
			first := w.under(oldFolder)
			unlock := w.lock(oldFolder)
			if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
				t.Fatal(err)
			}
			w.elsewhere()
			w.again(w.filmsVideo("a", time.Now()))
			if !w.crash(at) {
				t.Fatal("this stage was never reached")
			}
			if got := w.under(oldFolder); !slices.Equal(got, first) {
				t.Errorf("of the first copy there is %q", got)
			}
			if state := w.state(ids[0]); (state == model.ItemHave) != isFiled {
				t.Errorf("it is %s", state)
			}
			w.wantOld(ids[0], map[bool]int{true: len(first)}[isFiled])
			unlock()
			w.start()
			w.untilHave(show, "a")
			w.untilReplaced(ids[0])
			w.must(w.stop())
			w.wantOneCopy(ids[0])
		})
	}
}

// Of an earlier copy goes only what dlish wrote and nobody changed, and nothing that is in use.
func TestWhatStaysOfAnEarlierCopy(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change func(w *world, id int64, video string)
		stays  bool // the video of the earlier copy
	}{
		"nothing": {func(*world, int64, string) {}, false},
		"a file that someone changed": {func(w *world, _ int64, video string) {
			w.must(os.WriteFile(video, []byte("another cut"), 0o644))
		}, true},
		"a file that was touched": {func(w *world, _ int64, video string) {
			w.must(os.Chtimes(video, time.Now(), time.Now().Add(-2*time.Hour)))
		}, true},
		// As on a disk that takes two names for one.
		"another name of the new video": {func(w *world, id int64, video string) {
			info, err := os.Stat(video)
			w.must(err)
			w.must(os.Remove(video))
			w.must(os.Link(w.media(id), video))
			w.must(os.Chtimes(video, info.ModTime(), info.ModTime()))
		}, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, show, ids := olderCopy(t)
			video := w.media(ids[0])
			w.must(os.WriteFile(filepath.Join(filepath.Dir(video), "notes.txt"), []byte("mine"), 0o644))
			unlock := w.lock(oldFolder)
			if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
				t.Fatal(err)
			}
			w.elsewhere()
			w.again(w.filmsVideo("a", time.Now()))
			w.start()
			w.untilHave(show, "a")
			w.must(w.stop())
			unlock()
			test.change(w, ids[0], video)
			w.queue.tidy(t.Context(), true)
			want := []string{filepath.Join(oldFolder, "notes.txt")}
			if test.stays {
				want = append(want, filepath.Join(oldFolder, filepath.Base(video)))
			}
			got := w.under(oldFolder)
			slices.Sort(want)
			slices.Sort(got)
			if !slices.Equal(got, want) {
				t.Errorf("of the first copy there is %q, want %q", got, want)
			}
			w.wantOld(ids[0], 0) // what stays is not dlish's any more
			if _, err := os.Stat(w.media(ids[0])); err != nil {
				t.Error(err)
			}
		})
	}
}

// Asked for again into the same folder, the files that could not be deleted are simply its files again.
func TestEarlierCopyBecomesTheNewOne(t *testing.T) {
	t.Parallel()
	w, show, ids := apart(t, "a")
	first := w.under(oldFolder)
	unlock := w.lock(oldFolder)
	if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	unlock()
	w.again(w.filmsVideo("a", time.Now()))
	w.start()
	w.untilHave(show, "a")
	w.must(w.stop())
	w.queue.tidy(t.Context(), true)
	if got := w.under(oldFolder); !slices.Equal(got, first) {
		t.Errorf("on disk %q, want %q", got, first)
	}
	w.wantOld(ids[0], 0)
	files, err := w.store.ListFiles(t.Context(), ids[0])
	w.must(err)
	if slices.ContainsFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileMedia) && file.Found }) {
		t.Errorf("it is no longer dlish's own: %+v", files)
	}
}

// The library of the earlier copy is away. That holds up nothing else.
func TestEarlierCopyWaitsForItsDisk(t *testing.T) {
	t.Parallel()
	w, show, ids := olderCopy(t)
	first := w.under(oldFolder)
	unlock := w.lock(oldFolder)
	if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	unlock()
	w.elsewhere()
	w.again(w.filmsVideo("a", time.Now()))
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	w.at("completed", func() { w.must(os.Rename(marker, marker+".away")) })
	w.start()
	w.untilHave(show, "a")
	w.until("the disk to go", func() bool { return !w.isThere(filing.MarkerName) })
	w.must(w.stop())
	w.queue.tidy(t.Context(), true)
	if got := w.under(oldFolder); len(got) > 0 {
		if !slices.Equal(got, first) {
			t.Errorf("of the first copy there is %q", got)
		}
		w.wantOld(ids[0], len(first))
	}
	w.must(os.Rename(marker+".away", marker))
	w.queue.checkLibrary(w.library, true)
	w.queue.tidy(t.Context(), true)
	w.wantOneCopy(ids[0])
}

// A video that came by its own link belongs to no show. What is left of its earlier copy goes as soon.
func TestEarlierCopyOfAPastedVideo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.dateDownload(time.Now().Add(-time.Hour))
	w.library.Template = oldFolder + "/{title} [{id}]"
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	item := w.add(link)
	w.untilJob(item, model.JobDone)
	unlock := w.lock(oldFolder)
	if deleted, err := w.queue.Delete(t.Context(), item.ID); err != nil || deleted.Problem == "" {
		t.Fatalf("%+v, %v", deleted, err)
	}
	unlock()
	w.elsewhere()
	w.again(link)
	w.until("the new copy", func() bool { return w.state(item.ID) == model.ItemHave })
	w.untilReplaced(item.ID)
	w.must(w.stop())
	w.wantOneCopy(item.ID)
}

// another adds a second library, in which everything is filed from now on, and returns the first.
func (w *world) another(path, template string) (first model.Library) {
	w.t.Helper()
	first = w.library
	w.must(filing.InitLibrary(path))
	var err error
	w.library, err = w.store.CreateLibrary(w.t.Context(), model.Library{Name: "Another", Path: path, Layout: first.Layout,
		Template: template, ProfileID: first.ProfileID})
	w.must(err)
	return first
}

// videosIn counts the files of videos in a folder, also in those of another library in it.
func videosIn(t *testing.T, folder string) int {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(folder, oldFolder, "*.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	return len(found)
}

// The folder of one library lies in that of another, or is a link to it. A new copy in one can then be the very files
// that are on record as old in the other.
func TestLibrariesThatOverlap(t *testing.T) {
	t.Parallel()
	t.Run("local", func(t *testing.T) { testOverlap(t, false) })
	t.Run("share", func(t *testing.T) { testOverlap(t, true) })
}

func testOverlap(t *testing.T, share bool) {
	t.Helper()
	const inFolders, plain = "{id}/{title} [{id}]", "{title} [{id}]"
	for name, overlap := range map[string]func(w *world) (first model.Library){
		"the new one lies in the old one": func(w *world) model.Library {
			return w.another(filepath.Join(w.library.Path, oldFolder), plain)
		},
		"the old one lies in the new one": func(w *world) model.Library {
			return w.another(filepath.Dir(w.library.Path), filepath.Base(w.library.Path)+"/"+inFolders)
		},
		"the new one is a link": func(w *world) model.Library {
			link := w.library.Path + "-link"
			w.must(os.Symlink(w.library.Path, link))
			return w.another(link, inFolders)
		},
		"the old one is a link": func(w *world) model.Library {
			folder := w.library.Path
			w.library.Path = folder + "-link"
			w.must(os.Symlink(folder, w.library.Path))
			w.must(w.store.UpdateLibrary(w.t.Context(), w.library))
			return w.another(folder, inFolders)
		},
	} {
		for _, isGone := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", its video gone"}[isGone], func(t *testing.T) {
				t.Parallel()
				w, show, ids := apart(t, "a")
				video := w.media(ids[0])
				unlock := w.lock(oldFolder)
				if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
					t.Fatal(err)
				}
				unlock()
				if isGone {
					w.must(os.Remove(video))
				}
				first := overlap(w)
				if share {
					w.queue.sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
				}
				w.again(w.filmsVideo("a", time.Now()))
				w.start()
				w.untilHave(show, "a")
				w.untilReplaced(ids[0])
				w.must(w.stop())
				w.queue.tidy(t.Context(), true)
				if videosIn(t, first.Path) != 1 {
					t.Error("the new copy was deleted")
				}
				files, err := w.store.ListFiles(t.Context(), ids[0])
				w.must(err)
				for _, file := range files {
					if _, err := os.Stat(filepath.Join(w.library.Path, file.Path)); err != nil || file.LibraryID != w.library.ID {
						t.Errorf("on record in library %d: %v", file.LibraryID, err)
					}
				}
				if share {
					for _, file := range files {
						if file.Found != (!isGone || file.Kind != string(filing.FileMedia)) {
							t.Errorf("wrong ownership: %+v", file)
						}
					}
					return
				}
				deleted, err := w.queue.Delete(t.Context(), ids[0])
				if err != nil || len(deleted.Left) != 0 || videosIn(t, first.Path) != 0 {
					t.Errorf("deleting the new copy: %+v, %v", deleted, err)
				}
			})
		}
	}
}

// Whether an old file is one of the new copy cannot be told while the library of that is away.
func TestEarlierCopyWaitsForTheOtherLibrary(t *testing.T) {
	t.Parallel()
	w, show, ids := olderCopy(t)
	unlock := w.lock(oldFolder)
	if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	first := w.another(filepath.Join(w.dir, "another"), "{title} [{id}]")
	w.again(w.filmsVideo("a", time.Now()))
	w.start()
	w.untilHave(show, "a")
	w.must(w.stop())
	unlock()
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	old, err := w.store.FilesToRemove(t.Context(), ids[0])
	w.must(err)
	wantAll := func(when string) {
		t.Helper()
		w.queue.tidy(t.Context(), true)
		if w.wantOld(ids[0], len(old)); videosIn(t, first.Path) != 1 || len(old) == 0 {
			t.Errorf("%s: deleted without a look at the other library", when)
		}
	}
	w.must(os.Rename(marker, marker+".away"))
	wantAll("not mounted")
	w.must(os.Rename(marker+".away", marker))
	// A disk that does not answer would hold up whoever looks, and with it all filing.
	w.queue.beginCheck(w.library.ID, &libraryCheck{done: make(chan struct{}), isLate: true})
	wantAll("no answer")
	w.queue.health.mu.Lock()
	delete(w.queue.health.checking, w.library.ID)
	w.queue.health.mu.Unlock()
	w.queue.tidy(t.Context(), true)
	if w.wantOld(ids[0], 0); videosIn(t, first.Path) != 0 {
		t.Error("the first copy is still there")
	}
	if _, err := os.Stat(w.media(ids[0])); err != nil {
		t.Error(err)
	}
}

// Someone deletes the video at the very moment that files of an earlier copy were deleted.
func TestDeletedWhileTheEarlierCopyGoes(t *testing.T) {
	t.Parallel()
	w, show, ids := olderCopy(t)
	unlock := w.lock(oldFolder)
	if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
		t.Fatal(err)
	}
	w.elsewhere()
	w.again(w.filmsVideo("a", time.Now()))
	w.start()
	w.untilHave(show, "a")
	w.must(w.stop())
	unlock()
	w.at("removed", func() { w.must(w.store.DeleteItem(t.Context(), ids[0])) })
	w.queue.tidy(t.Context(), true)
	left := w.under(newFolder)
	if w.wantOld(ids[0], len(left)); len(left) == 0 || len(w.under(oldFolder)) != 0 {
		t.Errorf("on disk %q", w.tree())
	}
	w.queue.tidy(t.Context(), true)
	if len(w.tree()) != 0 {
		t.Errorf("left behind %q", w.tree())
	}
}

// Subtitles that someone asked for later do not come with a new copy. Beside it, under its name, they stay its own.
// Nobody deleted a video that is only missing, so whatever is left of it stays.
func TestSubtitlesWhenAVideoIsFetchedAgain(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ isDeleted, moves bool }{
		"missing":                    {false, false},
		"missing, to another folder": {false, true},
		"deleted":                    {true, false},
		"deleted, to another folder": {true, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w, show, ids := olderCopy(t)
			w.fake.OnSubs("a", writeSubs)
			w.start()
			w.must(w.queue.GetSubtitles(t.Context(), ids[0], english))
			w.until("the subtitles", func() bool { return w.isThere(oldFolder + "/Video a [a].en.srt") })
			w.untilJob(store.Item{ID: ids[0]}, model.JobDone)
			w.restart()
			if test.isDeleted {
				unlock := w.lock(oldFolder)
				if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil {
					t.Fatal(err)
				}
				unlock()
			} else {
				w.must(os.Remove(w.media(ids[0])))
				w.must(w.store.MarkMissing(t.Context(), ids[0]))
			}
			before := w.under(oldFolder)
			if test.moves {
				w.elsewhere()
			}
			w.again(w.filmsVideo("a", time.Now()))
			w.start()
			w.untilHave(show, "a")
			w.untilReplaced(ids[0])
			w.must(w.stop())
			w.queue.tidy(t.Context(), true)

			isThere := w.isThere(oldFolder + "/Video a [a].en.srt")
			if isThere != (!test.isDeleted || !test.moves) {
				t.Errorf("its subtitles are there: %v; on disk %q", isThere, w.tree())
			}
			if test.moves && !test.isDeleted && !slices.Equal(w.under(oldFolder), before) {
				t.Errorf("of the first copy there is %q, want %q", w.under(oldFolder), before)
			}
			files, err := w.store.ListFiles(t.Context(), ids[0])
			w.must(err)
			isRecorded := slices.ContainsFunc(files, func(file store.File) bool { return file.Kind == string(filing.FileSubtitle) && !file.Found })
			if isRecorded == test.moves {
				t.Errorf("its subtitles are on record: %v", isRecorded)
			}
			if !test.moves {
				if _, err := w.queue.Delete(t.Context(), ids[0]); err != nil || len(w.tree()) != 0 {
					t.Errorf("%v; left %q", err, w.tree())
				}
			}
		})
	}
}

func TestDeleteAfterGivingUpTheNewCopy(t *testing.T) {
	t.Parallel()
	for _, before := range []string{"deleted", "sidecars", "all back"} {
		for _, many := range []bool{false, true} {
			t.Run(before+map[bool]string{false: "/one", true: "/among many"}[many], func(t *testing.T) {
				t.Parallel()
				checkCancelledCopy(t, before, many)
			})
		}
	}
}

func checkCancelledCopy(t *testing.T, before string, many bool) {
	t.Helper()
	ctx := t.Context()
	w, _, ids := apart(t, "a")
	id := ids[0]
	files, err := w.store.ListFiles(ctx, id)
	w.must(err)
	var size int64
	for _, file := range files {
		size += file.Size
	}
	video, moved := w.media(id), filepath.Join(w.dir, "moved.mkv")
	if before == "deleted" {
		w.must(w.store.DeleteItem(ctx, id))
	} else {
		w.must(os.Rename(video, moved))
		w.must(w.store.MarkMissing(ctx, id))
	}
	w.again(w.filmsVideo("a", time.Now()))
	job, err := w.store.OpenJob(ctx, id)
	w.must(err)
	w.must(w.queue.Cancel(ctx, job.ID))
	if w.state(id) != model.ItemWanted || len(files) < 2 {
		t.Fatalf("state %s, files %+v", w.state(id), files)
	}
	if before == "all back" {
		w.must(os.Rename(moved, video))
	}
	if many {
		scope := store.Scope{Items: ids}
		plan := w.plan(scope)
		if before == "sidecars" {
			// As for a missing video, the group leaves its sidecars for a person to decide.
			if len(plan.Goes) != 0 || len(plan.Stays) != 1 || plan.Stays[0].Why != WhyMissing {
				t.Fatalf("plan %+v", plan)
			}
			return
		}
		if len(plan.Goes) != 1 || !plan.Goes[0].HasFiles || plan.Goes[0].Bytes != size {
			t.Fatalf("plan %+v, want %d bytes", plan, size)
		}
		w.must(w.queue.StartDeletion(ctx, scope, yesTo(plan)))
		_, err = w.queue.deleteAgreed(ctx)
		w.must(err)
	} else {
		shown, err := w.queue.PreviewDelete(ctx, id)
		w.must(err)
		if len(shown) != len(files) {
			t.Fatalf("shown %+v, want %+v", shown, files)
		}
		for i, file := range files {
			want := filing.FateGoes
			if before == "sidecars" && file.Kind == string(filing.FileMedia) {
				want = filing.FateGone
			}
			if shown[i].File != file || shown[i].Fate != want {
				t.Fatalf("shown %+v, want %+v", shown[i], file)
			}
		}
		_, err = w.queue.Delete(ctx, id)
		w.must(err)
	}
	if w.state(id) != model.ItemDeleted || len(w.tree()) != 0 {
		t.Errorf("state %s, left %q", w.state(id), w.tree())
	}
	w.wantOld(id, 0)
}

func TestDeleteAfterGivingUpWithAllFilesGone(t *testing.T) {
	t.Parallel()
	w, _, ids := apart(t, "a")
	ctx := t.Context()
	w.must(os.Rename(filepath.Join(w.library.Path, oldFolder), filepath.Join(w.dir, "elsewhere")))
	w.again(w.filmsVideo("a", time.Now()))
	job, err := w.store.OpenJob(ctx, ids[0])
	w.must(err)
	w.must(w.queue.Cancel(ctx, job.ID))
	plan := w.plan(store.Scope{Items: ids})
	if len(plan.Goes) != 1 || plan.Goes[0].HasFiles || plan.Goes[0].Bytes != 0 {
		t.Fatalf("only the entry should go: %+v", plan)
	}
}

func TestDeleteReportsAChangedFileDuringCleanup(t *testing.T) {
	t.Parallel()
	w, _, ids := apart(t, "a")
	video := w.media(ids[0])
	w.must(os.WriteFile(video, []byte("another cut"), 0o644))
	w.at("buried", func() {
		// Let the regular round go first if it can.
		if w.queue.shelves.TryLock() {
			w.queue.shelves.Unlock()
			w.must(w.queue.finishDeleting(t.Context()))
		}
	})
	deleted, err := w.queue.Delete(t.Context(), ids[0])
	w.must(err)
	if !slices.Equal(deleted.Left, []string{video}) {
		t.Errorf("left %q, want %q", deleted.Left, video)
	}
}

func TestOwnershipNeedsTheSameFileSizeAndTime(t *testing.T) {
	t.Parallel()
	w, _, ids := apart(t, "a")
	ctx := t.Context()
	id := ids[0]
	video := w.media(id)
	info, err := os.Stat(video)
	w.must(err)
	w.must(w.store.DeleteItem(ctx, id))
	w.again(w.filmsVideo("a", time.Now()))
	w.another(filepath.Dir(video), "{title} [{id}]")
	file := store.File{LibraryID: w.library.ID, Path: filepath.Base(video), Size: info.Size(), ModifiedAt: info.ModTime(), Found: true}
	if !w.queue.knownByAnotherName(ctx, id, file) {
		t.Fatal("the other library leads to the same file")
	}
	changed := file
	changed.Size++
	if w.queue.knownByAnotherName(ctx, id, changed) {
		t.Error("accepted a different size")
	}
	changed = file
	changed.ModifiedAt = info.ModTime().Add(-time.Hour)
	if w.queue.knownByAnotherName(ctx, id, changed) {
		t.Error("accepted a different time")
	}
	other := filepath.Join(filepath.Dir(video), "another.mkv")
	data, err := os.ReadFile(video)
	w.must(err)
	w.must(os.WriteFile(other, data, 0o644))
	w.must(os.Chtimes(other, info.ModTime(), info.ModTime()))
	file.Path = filepath.Base(other)
	if w.queue.knownByAnotherName(ctx, id, file) {
		t.Error("accepted a different file of the same size and time")
	}
}

// Even on a local disk, equal size and time are sufficient reason to spare an older name.
func TestShareMatchingCopiesStay(t *testing.T) {
	t.Parallel()
	then := time.Now().Add(-time.Hour)
	w := newWorld(t)
	w.dateDownload(then)
	_, show, ids := w.fileApart("a")
	w.dateDownload(then)
	id := ids[0]
	original := w.under(oldFolder)
	w.must(w.store.DeleteItem(t.Context(), id))
	w.elsewhere()
	w.again(w.filmsVideo("a", time.Now()))
	w.start()
	w.untilHave(show, "a")
	w.untilReplaced(id)
	w.must(w.stop())
	if got := w.under(oldFolder); !slices.Equal(got, original) || len(w.under(newFolder)) != len(original) {
		t.Fatalf("on disk %q, want both copies", w.tree())
	}
}
