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
	w, show, ids := apart(t, "a")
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
			w, show, ids := apart(t, "a")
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
	w, show, ids := apart(t, "a")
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
			w, show, ids := apart(t, "a")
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
			w.must(os.Chtimes(video, time.Now(), time.Now().Add(-time.Hour)))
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
			w, show, ids := apart(t, "a")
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
	w, show, ids := apart(t, "a")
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
