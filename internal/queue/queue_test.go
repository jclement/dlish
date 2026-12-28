package queue

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
	"github.com/jclement/dlish/internal/ytdlp/ytdlptest"
)

const testProxy = "http://dlish:secret@127.0.0.1:1"

// ---- A world to test in ----

// versions is a pretend updater. The last binary is the current one.
type versions struct {
	mu       sync.Mutex
	bins     []updater.Binary
	next     *updater.Binary // what Update installs
	rejected map[string]string
	updates  int
}

func (v *versions) Use() (updater.Binary, func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.bins[len(v.bins)-1], func() {}
}

func (v *versions) UsePrevious() (updater.Binary, func(), bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.bins) < 2 {
		return updater.Binary{}, nil, false
	}
	return v.bins[len(v.bins)-2], func() {}, true
}

func (v *versions) Update(context.Context) (updater.Binary, bool, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.updates++
	if v.next == nil {
		return v.bins[len(v.bins)-1], false, nil
	}
	v.bins, v.next = append(v.bins, *v.next), nil
	return v.bins[len(v.bins)-1], true, nil
}

func (v *versions) Rollback(bad, reason string) (updater.Binary, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.bins[len(v.bins)-1].Version != bad {
		return v.bins[len(v.bins)-1], updater.ErrNotCurrent
	}
	if len(v.bins) < 2 {
		return v.bins[0], updater.ErrNothingOlder
	}
	last := len(v.bins) - 1
	v.rejected = map[string]string{v.bins[last].Version: reason}
	v.bins = v.bins[:last]
	return v.bins[last-1], nil
}

func (v *versions) Status() updater.Status {
	v.mu.Lock()
	defer v.mu.Unlock()
	return updater.Status{Current: v.bins[len(v.bins)-1].Version, Channel: updater.Nightly, Rejected: v.rejected}
}

type world struct {
	t        *testing.T
	dir      string // of the database
	fake     *ytdlptest.Fake
	store    *store.Store
	versions *versions
	queue    *Queue
	library  model.Library // a plain library, so that names are easy to foresee
	stop     func() error  // stops Run; safe to call twice
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{t: t, fake: ytdlptest.New(t)}
	dir := t.TempDir()
	w.versions = &versions{bins: []updater.Binary{{Version: "2026.01.01", Path: w.fake.Bin("2026.01.01")}}}
	w.open(dir)
	library := model.Library{Name: "Test", Path: filepath.Join(dir, "test"), Layout: model.LayoutPlain, ProfileID: w.profile(false)}
	w.must(filing.InitLibrary(library.Path))
	var err error
	w.library, err = w.store.CreateLibrary(t.Context(), library)
	w.must(err)
	return w
}

// profile returns one of the starting qualities.
func (w *world) profile(audio bool) int64 {
	w.t.Helper()
	profiles, err := w.store.ListProfiles(w.t.Context())
	w.must(err)
	return profiles[slices.IndexFunc(profiles, func(p model.Profile) bool { return p.AudioOnly == audio })].ID
}

// open opens the database in dir and makes a queue that does not wait long for anything.
func (w *world) open(dir string) {
	w.t.Helper()
	w.dir = dir
	db, err := store.Open(w.t.Context(), filepath.Join(dir, "dlish.db"), filepath.Join(dir, "media"))
	w.must(err)
	w.t.Cleanup(func() { _ = db.Close() })
	w.store = db
	w.queue, err = New(w.t.Context(), Config{Store: db, Versions: w.versions, Runner: ytdlp.Runner{ProxyURL: testProxy},
		Gap: func() time.Duration { return time.Millisecond }})
	w.must(err)
	w.queue.schedule.poll, w.queue.schedule.health = 20*time.Millisecond, 100*time.Millisecond
	w.queue.moveDisk = moveTestDisk(os.Getenv(moveWorld))
	w.queue.updates.checked = time.Now() // no update unless a test wants one
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) start() {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.queue.Run(ctx) }()
	w.stop = sync.OnceValue(func() error { cancel(); return <-done })
	w.t.Cleanup(func() { _ = w.stop() })
}

// add looks a link up and queues it.
func (w *world) add(link string) store.Item {
	w.t.Helper()
	probe, err := w.queue.Probe(w.t.Context(), link)
	w.must(err)
	item, err := w.queue.Add(w.t.Context(), *probe.Media, store.Route{LibraryID: w.library.ID, Reason: "test"}, 0, false)
	w.must(err)
	return item
}

func (w *world) until(what string, met func() bool) {
	w.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); !met(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			w.t.Fatalf("waited too long for %s; yt-dlp ran: %q", what, w.fake.Log())
		}
	}
}

// job returns the item's latest job, finished or not.
func (w *world) job(item store.Item) store.Job {
	w.t.Helper()
	jobs, err := w.store.ListJobs(w.t.Context(), -1)
	w.must(err)
	for _, job := range jobs {
		if job.ItemID == item.ID {
			return job
		}
	}
	w.t.Fatalf("item %d has no job", item.ID)
	return store.Job{}
}

func (w *world) untilJob(item store.Item, state model.JobState) store.Job {
	w.t.Helper()
	w.until("the job to be "+string(state), func() bool { return w.job(item).State == state })
	job := w.job(item)
	if state == model.JobDone { // its folder goes just after that
		w.until("the job's folder to go", func() bool {
			left, err := filepath.Glob(filepath.Join(w.library.Path, ".dlish", fmt.Sprintf("%d-*", job.ID)))
			return err == nil && len(left) == 0
		})
	}
	return job
}

// tree lists the files in the library, without its marker.
// It passes over those with which dlish checks now and then whether the disk can be written.
func (w *world) tree() []string {
	w.t.Helper()
	files := []string{}
	w.must(filepath.WalkDir(w.library.Path, func(path string, entry os.DirEntry, err error) error {
		name, _ := filepath.Rel(w.library.Path, path)
		if errors.Is(err, os.ErrNotExist) && path != w.library.Path {
			return nil // dlish deleted that folder just now
		}
		if err == nil && !entry.IsDir() && name != filing.MarkerName && !strings.HasPrefix(filepath.Base(name), ".dlish-check-") {
			files = append(files, name)
		}
		return err
	}))
	return files
}

// wantFiled checks that a video and its sidecars are in place, and nothing else is.
func (w *world) wantFiled(item store.Item) {
	w.t.Helper()
	tree := w.tree()
	recorded, err := w.store.ListFiles(w.t.Context(), item.ID)
	w.must(err)
	names := []string{}
	for _, file := range recorded {
		names = append(names, file.Path)
	}
	slices.Sort(names)
	slices.Sort(tree)
	if !slices.Equal(names, tree) || !slices.ContainsFunc(tree, func(name string) bool { return strings.HasSuffix(name, ".mkv") }) {
		w.t.Errorf("on disk: %q\nrecorded: %q", tree, names)
	}
	if got, err := w.store.GetItem(w.t.Context(), item.ID); err != nil || got.State != model.ItemHave {
		w.t.Errorf("the item is %s, %v", got.State, err)
	}
}

// waitFor is a shell command that waits until a test calls Touch.
func waitFor(name string) string {
	return `until [ -f "$D/` + name + `" ]; do sleep 0.05; done`
}

// ---- Tests ----

func TestDownloadIsFiled(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	if job := w.untilJob(item, model.JobDone); job.YtdlpVersion != "2026.01.01" {
		t.Errorf("version %q", job.YtdlpVersion)
	}
	w.wantFiled(item)
	for _, name := range w.tree() {
		content, err := os.ReadFile(filepath.Join(w.library.Path, name))
		w.must(err)
		if strings.Contains(string(content), "secret") {
			t.Errorf("%s holds a secret", name)
		}
	}
	if _, err := w.queue.Add(t.Context(), item.Media, item.Route, 0, true); !isKnown(err) {
		t.Errorf("adding a video that is there: %v", err)
	}
}

func isKnown(err error) bool {
	var refused *Refusal
	return errors.As(err, &refused) && refused.Known
}

// The preview must name the very file that arrives, in every layout.
func TestPreviewIsWhereItLands(t *testing.T) {
	t.Parallel()
	for layout, audio := range map[model.Layout]bool{model.LayoutShow: false, model.LayoutVideo: false,
		model.LayoutMusicVideo: false, model.LayoutMusic: true, model.LayoutPlain: false} {
		t.Run(string(layout), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.library.Layout, w.library.ProfileID = layout, w.profile(audio)
			w.must(w.store.UpdateLibrary(t.Context(), w.library))
			probe, err := w.queue.Probe(t.Context(), w.fake.Video("example.test", "one", nil))
			w.must(err)
			plan, err := w.queue.Preview(t.Context(), *probe.Media, nil, w.library, 0)
			w.must(err)
			w.start()
			item := w.add(probe.Media.URL)
			w.untilJob(item, model.JobDone)
			if tree := w.tree(); !slices.Contains(tree, filepath.FromSlash(plan.MediaPath())) {
				t.Errorf("previewed %q, found %q", plan.MediaPath(), tree)
			}
		})
	}
}

func TestEveryErrorClass(t *testing.T) {
	t.Parallel()
	type want struct {
		class model.ErrorClass
		state model.JobState
	}
	w := newWorld(t)
	w.start()
	items := map[string]store.Item{}
	tests := map[string]want{
		"The read operation timed out":                   {model.ErrNetwork, model.JobWaiting},
		"HTTP Error 429: Too Many Requests":              {model.ErrRateLimited, model.JobWaiting},
		"Sign in to confirm your age":                    {model.ErrNeedsLogin, model.JobNeedsUser},
		"Join this channel to get access":                {model.ErrMembersOnly, model.JobNeedsUser},
		"Private video":                                  {model.ErrUnavailable, model.JobNeedsUser},
		"This live event will begin in 2 hours":          {model.ErrNotLiveYet, model.JobWaiting},
		"Unable to extract player":                       {model.ErrExtractor, model.JobWaiting},
		"This video has DRM protection":                  {model.ErrUnsupported, model.JobNeedsUser},
		"Tunnel connection failed: 470 blocked by dlish": {model.ErrBlocked, model.JobNeedsUser},
		"No space left on device":                        {model.ErrDiskFull, model.JobWaiting}, // but not the library's disk
		"Something nobody has seen before":               {model.ErrUnknown, model.JobWaiting},
	}
	for words, want := range tests {
		name := string(want.class)
		link := w.fake.Video(name+"-site.test", name, nil) // a site each, so that none waits for another
		w.fake.OnDownload(name, `fail "`+words+`"`)
		items[words] = w.add(link)
	}
	for words, want := range tests {
		job := w.untilJob(items[words], want.state)
		if job.ErrorClass != want.class || job.ErrorText == "" || !strings.Contains(job.ErrorDetail, words) {
			t.Errorf("%q: class %s, %q, %q", words, job.ErrorClass, job.ErrorText, job.ErrorDetail)
		}
		if (want.state == model.JobWaiting) != job.RunAfter.After(time.Now()) {
			t.Errorf("%q: next try at %s", words, job.RunAfter)
		}
	}
	pauses, err := w.store.SitePauses(t.Context())
	w.must(err)
	if len(pauses) != 1 || pauses["rate_limited-site.test"].IsZero() {
		t.Errorf("paused sites: %v", pauses)
	}
	if tree := w.tree(); slices.ContainsFunc(tree, func(name string) bool { return !strings.HasPrefix(name, ".dlish/") }) {
		t.Errorf("failures left files: %q", tree)
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	for _, name := range []string{"a1", "a2", "b1", "c1", "d1"} {
		w.fake.Video(name[:1]+".test", name, nil)
		w.fake.OnDownload(name, waitFor("go"))
		w.add("https://" + name[:1] + ".test/" + name)
	}
	w.start()
	w.until("three downloads", func() bool { return w.fake.Count("download") == 3 })
	time.Sleep(200 * time.Millisecond) // long enough for a fourth to have started
	if got := w.fake.Log(); w.fake.Count("download") != 3 || w.fake.Count("download a2") != 0 {
		t.Errorf("runs with a limit of 3 and one per site: %q", got)
	}
	w.fake.Touch("go")
	w.until("all of them", func() bool {
		done, err := w.store.ListJobs(t.Context(), -1, model.JobDone)
		return err == nil && len(done) == 5
	})
}

func TestGapBetweenDownloadsOfASite(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.Gap = func() time.Duration { return time.Hour }
	w.queue.crashAt = func(stage string) {
		if stage == "completed" { // done in the store, but the run has not ended
			time.Sleep(100 * time.Millisecond)
		}
	}
	first, second := w.add(w.fake.Video("a.test", "one", nil)), w.add(w.fake.Video("music.a.test", "two", nil))
	other := w.add(w.fake.Video("b.test", "three", nil))
	w.start()
	w.untilJob(first, model.JobDone)
	w.untilJob(other, model.JobDone)
	time.Sleep(100 * time.Millisecond) // several looks for work
	if job := w.job(second); job.State != model.JobQueued {
		t.Errorf("the second download of the site is %s", job.State)
	}
	w.until("both runs to end, which begins their gaps", func() bool {
		w.queue.mu.Lock()
		defer w.queue.mu.Unlock()
		return len(w.queue.siteFree) == 2
	})
	w.queue.mu.Lock()
	clear(w.queue.siteFree)
	w.queue.mu.Unlock()
	w.untilJob(second, model.JobDone)
}

func TestPauseAndResume(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `[ -f media.part ] && progress media.f1.mp4 500 1000
echo partial > media.part; `+waitFor("go")+`; rm media.part`)
	item := w.add(link)
	w.until("the download", func() bool { return w.fake.Count("download") == 1 })
	w.must(w.queue.Pause(t.Context()))
	if job := w.untilJob(item, model.JobQueued); job.Attempt != 0 || job.ErrorClass != "" {
		t.Errorf("a pause counted as a failure: %+v", job)
	}
	if tree := w.tree(); len(tree) != 1 || filepath.Base(tree[0]) != "media.part" {
		t.Errorf("what was downloaded so far: %q", tree)
	}
	w.fake.Touch("go")
	time.Sleep(100 * time.Millisecond)
	if w.fake.Count("download") != 1 {
		t.Error("something started while paused")
	}
	again, err := New(t.Context(), w.queue.Config)
	if err != nil || !again.Paused() {
		t.Errorf("a restart forgot the pause: %v", err)
	}
	w.must(w.queue.Resume(t.Context()))
	w.untilJob(item, model.JobDone)
	w.wantFiled(item)
}

func TestShutdownLeavesJobsResumable(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", waitFor("go"))
	item := w.add(link)
	w.until("the download", func() bool { return w.fake.Count("download") == 1 })
	started := time.Now()
	w.must(w.stop())
	if took := time.Since(started); took > 12*time.Second {
		t.Errorf("stopping took %s", took)
	}
	if job := w.job(item); job.State != model.JobQueued || job.Attempt != 0 {
		t.Errorf("after stopping: %+v", job)
	}
}

func TestCancel(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `echo partial > media.part; `+waitFor("go"))
	item := w.add(link)
	w.until("the download", func() bool { return len(w.tree()) == 1 })
	w.must(w.queue.Cancel(t.Context(), w.job(item).ID))
	w.until("staging to be gone", func() bool { return len(w.tree()) == 0 })
	if job := w.job(item); job.State != model.JobCancelled {
		t.Errorf("the job is %s", job.State)
	}
	if err := w.queue.Cancel(t.Context(), w.job(item).ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("cancelling twice: %v", err)
	}
	w.fake.Touch("go")
	again := w.add(link) // changing one's mind needs no confirmation
	w.untilJob(again, model.JobDone)
	w.wantFiled(again)
}

// Someone puts their own file at the video's place just as filing begins, so it fails after the
// sidecars moved. Cancelling must take those back and leave the other file alone.
func TestCancelAfterFilingFailed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	link := w.fake.Video("example.test", "one", nil)
	probe, err := w.queue.Probe(t.Context(), link)
	w.must(err)
	plan, err := w.queue.Preview(t.Context(), *probe.Media, nil, w.library, 0)
	w.must(err)
	theirs := filepath.Join(w.library.Path, filepath.FromSlash(plan.MediaPath()))
	w.queue.crashAt = func(stage string) {
		if stage == "journal" {
			_ = os.WriteFile(theirs, []byte("someone's own"), 0o644)
		}
	}
	w.queue.schedule.unknown = 0
	w.start()
	item := w.add(link)
	job := w.untilJob(item, model.JobNeedsUser)
	if !strings.Contains(job.ErrorText, "never overwrites") {
		t.Errorf("the failure says %q", job.ErrorText)
	}
	if len(w.tree()) < 3 {
		t.Errorf("filing had not begun: %q", w.tree())
	}
	w.must(w.queue.Cancel(t.Context(), job.ID))
	if tree := w.tree(); len(tree) != 1 {
		t.Errorf("after cancelling: %q", tree)
	}
	if content, err := os.ReadFile(theirs); err != nil || string(content) != "someone's own" {
		t.Errorf("their file: %q, %v", content, err)
	}
}

// The database is lost but the library is not: the copy on disk is recognised by the info file that
// the engine wrote, and kept.
func TestVideoAlreadyOnDisk(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	first := w.add(link)
	w.untilJob(first, model.JobDone)
	w.must(w.stop())
	before := w.tree()

	library := w.library
	w.open(t.TempDir())
	library.ID, library.ProfileID = 0, w.profile(false)
	var err error
	w.library, err = w.store.CreateLibrary(t.Context(), library)
	w.must(err)
	w.start()
	second := w.add(link)
	if job := w.untilJob(second, model.JobDone); job.ErrorClass != "" {
		t.Errorf("job: %+v", job)
	}
	w.wantFiled(second)
	if after := w.tree(); !slices.Equal(before, after) {
		t.Errorf("the library changed from %q to %q", before, after)
	}
}

func TestLiveStreams(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	for _, status := range []string{"is_upcoming", "is_live"} {
		probe, err := w.queue.Probe(t.Context(), w.fake.Video("example.test", status, map[string]any{"live_status": status}))
		w.must(err)
		var refused *Refusal
		_, err = w.queue.Add(t.Context(), *probe.Media, store.Route{LibraryID: w.library.ID}, 0, false)
		if !errors.As(err, &refused) || refused.Known {
			t.Errorf("%s: %v", status, err)
		}
	}
	replay := w.add(w.fake.Video("example.test", "replay", map[string]any{"live_status": "was_live"}))
	w.untilJob(replay, model.JobDone)
}

// A premiere can be found out only when downloading. It then waits for the start, asks again, and
// never records a stream that is still running.
func TestStreamThatTurnsOutNotToHaveStarted(t *testing.T) {
	t.Parallel()
	for name, ending := range map[string]string{
		"not started": `fail "Premieres in 2 hours"`,
		"running":     `exit 101`, // the filter in ytdlp's guardArgs
	} {
		t.Run(name, func(t *testing.T) { t.Parallel(); testStreamFoundLate(t, ending) })
	}
}

func testStreamFoundLate(t *testing.T, ending string) {
	w := newWorld(t)
	w.queue.schedule.notLive = 50 * time.Millisecond
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `[ -f "$D/over" ] || `+ending)
	item := w.add(link)
	w.fake.Video("example.test", "one", map[string]any{"live_status": "is_live"})
	w.start()
	w.until("it to ask again", func() bool { return w.fake.Count("probe") >= 3 })
	if w.fake.Count("download") != 1 {
		t.Errorf("a running stream was downloaded: %q", w.fake.Log())
	}
	w.until("the job to say so", func() bool { return strings.Contains(w.job(item).ErrorText, "stream") })
	w.fake.Touch("over")
	w.fake.Video("example.test", "one", map[string]any{"live_status": "was_live"})
	if job := w.untilJob(item, model.JobDone); job.Attempt != 0 {
		t.Errorf("waiting counted as %d attempts", job.Attempt)
	}
}

// untilHealthy waits until the libraries were looked at.
func (w *world) untilHealthy() {
	w.t.Helper()
	w.until("the library to be known", func() bool { _, isKnown := w.queue.Health()[w.library.ID]; return isKnown })
}

// A disk that is away keeps only its own downloads waiting, and those go on by themselves.
func TestLibraryAwayHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	other := model.Library{Name: "Other", Path: filepath.Join(w.dir, "other"), Layout: model.LayoutPlain, ProfileID: w.library.ProfileID}
	w.must(filing.InitLibrary(other.Path))
	other, err := w.store.CreateLibrary(t.Context(), other)
	w.must(err)
	first, second := w.add(w.fake.Video("example.test", "one", nil)), w.add(w.fake.Video("example.test", "two", nil))
	w.must(os.Remove(filepath.Join(w.library.Path, filing.MarkerName)))
	probe, err := w.queue.Probe(t.Context(), w.fake.Video("example.test", "three", nil))
	w.must(err)
	third, err := w.queue.Add(t.Context(), *probe.Media, store.Route{LibraryID: other.ID, Reason: "test"}, 0, false)
	w.must(err)
	w.start()
	w.untilJob(third, model.JobDone)
	for _, item := range []store.Item{first, second} {
		if job := w.job(item); job.State != model.JobQueued || job.ErrorClass != "" {
			t.Errorf("a job for the library that is away: %+v", job)
		}
	}
	w.must(filing.InitLibrary(w.library.Path))
	w.untilJob(first, model.JobDone)
	w.untilJob(second, model.JobDone)
}

func TestLibraryNotMounted(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.schedule.notMounted, w.queue.schedule.health = 50*time.Millisecond, time.Hour
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	w.start()
	w.untilHealthy()
	w.must(os.Remove(marker)) // so a download is the first to notice
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.until("a failure", func() bool { return strings.Contains(w.job(item).ErrorText, "mounted") })
	if tree := w.tree(); len(tree) != 0 || w.fake.Count("download") != 0 {
		t.Errorf("dlish touched a library that is not mounted: %q", tree)
	}
	next := w.add(w.fake.Video("example.test", "two", nil))
	time.Sleep(100 * time.Millisecond)
	if job := w.job(next); job.State != model.JobQueued {
		t.Errorf("another download tried the same library: %+v", job)
	}
	w.must(filing.InitLibrary(w.library.Path))
	w.queue.CheckLibraries(t.Context(), false)
	w.untilJob(next, model.JobDone)
	if job := w.untilJob(item, model.JobDone); job.Attempt != 0 {
		t.Errorf("waiting counted as %d attempts", job.Attempt)
	}
}

func TestCookiesAreUsedOnlyWhenNeeded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	jar := filepath.Join(t.TempDir(), "jar")
	w.must(os.WriteFile(jar, []byte("jar"), 0o600))
	link := w.fake.Video("www.example.test", "one", nil)
	w.fake.OnDownload("one", `[ $cookies = cookies ] || fail "Sign in to confirm your age"`)
	item := w.add(link)
	w.untilJob(item, model.JobNeedsUser)
	w.must(w.store.SaveCookie(t.Context(), "example.test", jar))
	w.must(w.queue.RetrySignIn(t.Context(), "example.test", true))
	w.untilJob(item, model.JobDone)
	stored, err := w.store.ListCookies(t.Context())
	if err != nil || stored[0].LastOKAt.IsZero() {
		t.Errorf("cookies: %+v, %v", stored, err)
	}
	w.untilJob(w.add(w.fake.Video("www.example.test", "two", nil)), model.JobDone)
	if w.fake.Count("download two 2026.01.01 cookies") != 0 {
		t.Error("cookies were used for a video that needs none")
	}
}

func TestDiskHold(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	free := int64(100)
	var mu sync.Mutex
	w.queue.setHold(&diskHold{libraryID: w.library.ID, path: w.library.Path, freeThen: free,
		measure: func(string) (int64, int64, error) { mu.Lock(); defer mu.Unlock(); return free, 0, nil }})
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	if problem := w.queue.Health()[w.library.ID].Problem; !strings.Contains(problem, "full") {
		t.Errorf("the library's problem is %q", problem)
	}
	time.Sleep(200 * time.Millisecond)
	if w.fake.Count("download") != 0 {
		t.Error("a download started on a full disk")
	}
	mu.Lock()
	free += roomToResume
	mu.Unlock()
	w.queue.Wake()
	w.untilJob(item, model.JobDone)
}

// ---- yt-dlp versions ----

func TestExtractorFailureLooksForAnUpdate(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.updates.checked = time.Now().Add(-2 * failuresCheckEvery)
	w.versions.next = &updater.Binary{Version: "2026.02.02", Path: w.fake.Bin("2026.02.02")}
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `[ "$V" = 2026.02.02 ] || fail "Unable to extract player"`)
	if job := w.untilJob(w.add(link), model.JobDone); job.YtdlpVersion != "2026.02.02" {
		t.Errorf("it worked with %s", job.YtdlpVersion)
	}
	other := w.fake.Video("other.test", "two", nil)
	w.fake.OnDownload("two", `fail "Unable to extract player"`)
	w.queue.schedule.soon = 0
	if job := w.untilJob(w.add(other), model.JobNeedsUser); job.Attempt != 2 || w.versions.updates != 1 {
		t.Errorf("%d attempts and %d updates; want 2 and 1", job.Attempt, w.versions.updates)
	}
}

func TestRollBackOnProof(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.schedule.soon = 0
	w.versions.bins = append(w.versions.bins, updater.Binary{Version: "2026.02.02", Path: w.fake.Bin("2026.02.02")})
	w.start()
	broken := `[ "$V" = 2026.01.01 ] || fail "Unable to extract player"`

	// Broken for both versions: nobody's fault, however often it happens.
	for _, name := range []string{"x1", "x2", "x3"} {
		link := w.fake.Video("gone.test", name, nil)
		w.fake.OnDownload(name, `fail "Unable to extract player"`)
		w.untilJob(w.add(link), model.JobNeedsUser)
	}
	// One video that only the old version can fetch, and then a success of the new one.
	link := w.fake.Video("odd.test", "y1", nil)
	w.fake.OnDownload("y1", broken)
	w.untilJob(w.add(link), model.JobDone)
	w.untilJob(w.add(w.fake.Video("odd.test", "y2", nil)), model.JobDone)
	link = w.fake.Video("odd.test", "y3", nil)
	w.fake.OnDownload("y3", broken)
	w.untilJob(w.add(link), model.JobDone)
	if status := w.versions.Status(); status.Current != "2026.02.02" {
		t.Fatalf("rolled back without proof: %v", status.Rejected)
	}
	// The second in a row on one site is proof.
	link = w.fake.Video("odd.test", "y4", nil)
	w.fake.OnDownload("y4", broken)
	w.untilJob(w.add(link), model.JobDone)
	w.until("the roll back", func() bool { return w.versions.Status().Current == "2026.01.01" })
	w.until("the explanation", func() bool { _, problem := w.queue.UpdateStatus(); return strings.Contains(problem, "odd.test") })
}

// Both links end in "clip", which is all that yt-dlp's ID says about them.
func TestSameNameOnTwoSites(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	generic := map[string]any{"extractor_key": "Generic", "title": "clip"}
	first := w.add(w.fake.Video("one.test", "clip", generic))
	w.untilJob(first, model.JobDone)
	second := w.add(w.fake.Video("two.test", "clip", generic))
	w.untilJob(second, model.JobDone)
	if files := w.tree(); second.ID == first.ID || len(files) != 6 {
		t.Errorf("items %d and %d, files %q", first.ID, second.ID, files)
	}
}

// The deciding vote against a version may come in after that version was replaced.
func TestLateVoteSparesTheNewVersion(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.schedule.soon = 0
	w.versions.bins = append(w.versions.bins, updater.Binary{Version: "2026.02.02", Path: w.fake.Bin("2026.02.02")})
	w.start()
	for _, name := range []string{"z1", "z2"} {
		link := w.fake.Video("odd.test", name, nil)
		commands := `[ "$V" = 2026.01.01 ] || fail "Unable to extract player"`
		if name == "z2" {
			commands += "\n: > \"$D/voting\"\n" + waitFor("go")
		}
		w.fake.OnDownload(name, commands)
		item := w.add(link)
		if name == "z1" {
			w.untilJob(item, model.JobDone)
			continue
		}
		w.until("the second opinion", func() bool { _, err := os.Stat(filepath.Join(w.fake.Dir, "voting")); return err == nil })
		w.versions.mu.Lock()
		w.versions.bins = append(w.versions.bins, updater.Binary{Version: "2026.03.03", Path: w.fake.Bin("2026.03.03")})
		w.versions.mu.Unlock()
		w.fake.Touch("go")
		w.untilJob(item, model.JobDone)
	}
	w.must(w.stop())
	if status := w.versions.Status(); status.Current != "2026.03.03" || len(status.Rejected) > 0 {
		t.Errorf("using %s, rejected %v", status.Current, status.Rejected)
	}
}
