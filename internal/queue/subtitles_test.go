package queue

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

var english = store.Subtitles{Langs: []string{"en"}}

const writeSubs = "echo words > media.en.srt"

// filed starts the queue and downloads one video.
func (w *world) filed(name string) store.Item {
	w.t.Helper()
	w.start()
	item := w.add(w.fake.Video("example.test", name, nil))
	w.untilJob(item, model.JobDone)
	return item
}

// snapshot is every file of the library with its content and time.
func (w *world) snapshot() map[string]string {
	w.t.Helper()
	files := map[string]string{}
	for _, name := range w.tree() {
		path := filepath.Join(w.library.Path, name)
		content, err := os.ReadFile(path)
		w.must(err)
		info, err := os.Stat(path)
		w.must(err)
		files[name] = info.ModTime().String() + string(content)
	}
	return files
}

// wantOnlyAdded checks that everything that was there is unchanged, and how many files came.
func (w *world) wantOnlyAdded(before map[string]string, added int) {
	w.t.Helper()
	after := w.snapshot()
	for name, content := range before {
		if after[name] != content {
			w.t.Errorf("%s changed", name)
		}
	}
	if len(after) != len(before)+added {
		w.t.Errorf("on disk %q, before %d files; want %d more", w.tree(), len(before), added)
	}
}

func TestSubtitlesAreFiled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	before := w.snapshot()
	w.fake.OnSubs("one", `echo "$args" > "$D/args"; `+writeSubs)
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, store.Subtitles{Langs: []string{"en", "fr"}, Auto: true}))
	w.until("the subtitles", func() bool { return len(w.tree()) == len(before)+1 && w.job(item).State == model.JobDone })
	w.untilJob(item, model.JobDone)
	w.wantOnlyAdded(before, 1)
	w.wantFiled(item)
	path := w.path("one", ".en.srt")
	if strings.TrimSuffix(path, ".en.srt") != strings.TrimSuffix(w.path("one", ".mkv"), ".mkv") {
		t.Errorf("filed as %s", path)
	}
	args, err := os.ReadFile(filepath.Join(w.fake.Dir, "args"))
	w.must(err)
	if !strings.Contains(string(args), "--sub-langs en,fr") || !strings.Contains(string(args), "--write-auto-subs") {
		t.Errorf("ran with %s", args)
	}
	if w.fake.Count("download") != 1 || w.fake.Count("subs") != 1 {
		t.Errorf("ran %q", w.fake.Log())
	}
	// It belongs to the video now, so it goes with it.
	deleted, err := w.queue.Delete(t.Context(), item.ID)
	if err != nil || len(deleted.Left) != 0 || len(w.tree()) != 0 {
		t.Errorf("deleted %+v, %v; left %q", deleted, err, w.tree())
	}
}

func TestSubtitlesNeverReplace(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	mine := strings.TrimSuffix(w.path("one", ".mkv"), ".mkv") + ".en.srt"
	w.must(os.WriteFile(mine, []byte("mine"), 0o644))
	before := w.snapshot()
	w.fake.OnSubs("one", writeSubs+"; echo mots > media.fr.srt")
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	w.until("the subtitles", func() bool { return w.fake.Count("subs") == 1 && w.job(item).State == model.JobDone })
	w.untilJob(item, model.JobDone)
	w.wantOnlyAdded(before, 1)
	// Only its own goes with the video.
	if _, err := w.queue.Delete(t.Context(), item.ID); err != nil {
		t.Error(err)
	}
	if left := w.tree(); len(left) != 1 || filepath.Join(w.library.Path, left[0]) != mine {
		t.Errorf("left %q", left)
	}
}

func TestNoSubtitles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	before := w.snapshot()
	shelf := store.Shelf{LibraryID: w.library.ID}
	ask := func(queued, known int) {
		t.Helper()
		asked, err := w.queue.GetAllSubtitles(t.Context(), shelf, english)
		if err != nil || asked != (store.AskedSubtitles{Queued: queued, Known: known}) {
			t.Errorf("asked %+v, %v", asked, err)
		}
	}
	ask(1, 0)
	w.until("the search", func() bool { return w.fake.Count("subs") == 1 && w.job(item).State == model.JobDone })
	w.wantOnlyAdded(before, 0)
	ask(0, 1)
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english)) // a person can still ask for that one
	w.until("another search", func() bool { return w.fake.Count("subs") == 2 && w.job(item).State == model.JobDone })
}

// Whatever goes wrong, the video stays as it was and nothing half written is left.
func TestSubtitlesFail(t *testing.T) {
	t.Parallel()
	for words, want := range map[string]struct {
		one, all model.JobState
	}{
		"HTTP Error 429: Too Many Requests": {model.JobWaiting, model.JobWaiting},
		"The read operation timed out":      {model.JobWaiting, model.JobWaiting},
		"Private video":                     {model.JobNeedsUser, model.JobDone},
		"Join this channel to get access":   {model.JobNeedsUser, model.JobDone},
		"Sign in to confirm your age":       {model.JobNeedsUser, model.JobNeedsUser},
	} {
		t.Run(words, func(t *testing.T) {
			t.Parallel()
			for _, isOne := range []bool{true, false} {
				w := newWorld(t)
				item := w.filed("one")
				before := w.snapshot()
				w.fake.OnSubs("one", `echo half > media.en.vtt; fail "`+words+`"`)
				state := want.all
				if isOne {
					state = want.one
					w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
				} else {
					_, err := w.queue.GetAllSubtitles(t.Context(), store.Shelf{LibraryID: w.library.ID}, english)
					w.must(err)
				}
				w.until("the job to be "+string(state), func() bool { return w.fake.Count("subs") == 1 && w.job(item).State == state })
				w.until("staging to go", func() bool { return len(w.tree()) == len(before) })
				w.wantOnlyAdded(before, 0)
				w.wantFiled(item)
				if none, err := w.store.HasNoSubtitles(t.Context(), item.ID); err != nil || none != (state == model.JobDone) {
					t.Errorf("noted as having none: %v, %v", none, err)
				}
				pauses, err := w.store.SitePauses(t.Context())
				w.must(err)
				if isPaused := len(pauses) == 1; isPaused != strings.Contains(words, "429") {
					t.Errorf("paused %v", pauses)
				}
			}
		})
	}
}

func TestCancelSubtitles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	before := w.snapshot()
	w.fake.OnSubs("one", "echo half > media.en.vtt; "+waitFor("never"))
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	w.until("the search", func() bool { return w.fake.Count("subs") == 1 })
	w.must(w.queue.Cancel(t.Context(), w.job(item).ID))
	w.until("staging to go", func() bool { return len(w.tree()) == len(before) })
	w.wantOnlyAdded(before, 0)
	w.wantFiled(item)

	// Deleting the video ends a search as well.
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	w.until("another search", func() bool { return w.fake.Count("subs") == 2 })
	if _, err := w.queue.Delete(t.Context(), item.ID); err != nil {
		t.Error(err)
	}
	w.untilTree(0)
	if job := w.job(item); job.State != model.JobCancelled {
		t.Errorf("the job is %s", job.State)
	}
}

func TestSubtitlesWithoutTheVideo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	w.must(os.Remove(w.path("one", ".mkv")))
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	job := w.untilJob(item, model.JobNeedsUser)
	if !strings.Contains(job.ErrorText, "not where dlish put it") || w.fake.Count("subs") != 0 {
		t.Errorf("%q, ran %q", job.ErrorText, w.fake.Log())
	}
	var refused *Refusal
	for _, want := range []store.Subtitles{{}, {Langs: []string{"--exec"}}} {
		if err := w.queue.GetSubtitles(t.Context(), item.ID, want); !errors.As(err, &refused) {
			t.Errorf("%+v: %v", want, err)
		}
	}
	w.must(w.store.MarkMissing(t.Context(), item.ID))
	if err := w.queue.GetSubtitles(t.Context(), item.ID, english); !isKnown(err) {
		t.Errorf("for a missing video: %v", err)
	}
}

func TestSubtitlesKilledWhileFiling(t *testing.T) {
	t.Parallel()
	for _, at := range []string{"downloaded 1", "journal 1", "journal 2", "journal 3", "filed 1"} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			item := w.filed("one")
			w.must(w.stop())
			before := w.snapshot()
			w.fake.OnSubs("one", writeSubs+"; echo mots > media.fr.srt")
			w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
			if !w.crash(at) {
				t.Fatal("this stage was never reached")
			}
			w.open(w.dir) // as the next start of dlish does
			w.start()
			w.untilJob(item, model.JobDone)
			w.wantOnlyAdded(before, 2)
			w.wantFiled(item)
			files, err := w.store.ListFiles(t.Context(), item.ID)
			w.must(err)
			if slices.ContainsFunc(files, func(file store.File) bool { return file.Found || file.ModifiedAt.IsZero() }) {
				t.Errorf("not all its own: %+v", files)
			}
		})
	}
}

// Many searches keep a site's pace: one at a time, and none while it wants calm.
func TestManySubtitles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	var items []store.Item
	for _, name := range []string{"a", "b", "c"} {
		items = append(items, w.add(w.fake.Video("example.test", name, nil)))
		w.fake.OnSubs(name, `[ -f "$D/busy" ] && echo two >> "$D/overlap"; touch "$D/busy"; sleep 0.1; rm "$D/busy"
			[ -f "$D/calm" ] || { touch "$D/calm"; fail "HTTP Error 429: Too Many Requests"; }`)
	}
	for _, item := range items {
		w.untilJob(item, model.JobDone)
	}
	asked, err := w.queue.GetAllSubtitles(t.Context(), store.Shelf{LibraryID: w.library.ID}, english)
	if err != nil || asked.Queued != 3 {
		t.Fatalf("asked %+v, %v", asked, err)
	}
	w.until("the site to want calm", func() bool { pauses, err := w.store.SitePauses(t.Context()); return err == nil && len(pauses) == 1 })
	time.Sleep(300 * time.Millisecond) // long enough for another to have started
	if got := w.fake.Count("subs"); got != 1 {
		t.Errorf("asked %d times while the site wanted calm", got)
	}
	if _, err := os.Stat(filepath.Join(w.fake.Dir, "overlap")); err == nil {
		t.Error("two ran at once")
	}
}
