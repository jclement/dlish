package queue

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

const refuse = `fail "HTTP Error 429: Too Many Requests"`

// backlog queues videos of example.test as an old channel does, in this order.
func (w *world) backlog(names ...string) (items []store.Item) {
	w.t.Helper()
	for _, name := range names {
		probe, err := w.queue.Probe(w.t.Context(), w.fake.Video("example.test", name, nil))
		w.must(err)
		item, _, err := w.store.AddItem(w.t.Context(), *probe.Media, store.Route{LibraryID: w.library.ID, Reason: "test"})
		w.must(err)
		_, _, err = w.store.EnqueueJob(w.t.Context(), store.NewJob{ItemID: item.ID, Site: "example.test", Priority: store.PriorityBackfill})
		w.must(err)
		items = append(items, item)
	}
	return items
}

// searchAll has three videos on disk, lets their searches run these commands, and asks for all of them with four
// downloads waiting.
func (w *world) searchAll(commands string) (videos, downloads []store.Item) {
	w.t.Helper()
	for _, name := range []string{"s1", "s2", "s3"} {
		videos = append(videos, w.filed(name))
		w.fake.OnSubs(name, commands)
		w.must(w.stop())
		w.open(w.dir)
	}
	downloads = w.backlog("d1", "d2", "d3", "d4")
	asked, err := w.queue.GetAllSubtitles(w.t.Context(), store.Shelf{LibraryID: w.library.ID}, english)
	if err != nil || asked.Queued != 3 {
		w.t.Fatalf("asked %+v, %v", asked, err)
	}
	return videos, downloads
}

// runs lists what yt-dlp did after its lookups, as "download d1".
func (w *world) runs() (runs []string) {
	for _, line := range w.fake.Log() {
		if words := strings.Fields(line); len(words) > 1 && words[0] != "probe" {
			runs = append(runs, words[0]+" "+words[1])
		}
	}
	return runs
}

// When the site refuses a search, downloads go first afterwards, however many searches wait.
func TestRefusedSearchesLetDownloadsGoFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	videos, downloads := w.searchAll(refuse)
	w.queue.schedule.sitePause = 50 * time.Millisecond
	w.queue.schedule.refused = []time.Duration{100 * time.Millisecond, 100 * time.Millisecond}
	before := len(w.runs())
	w.start()
	for _, item := range downloads {
		w.untilJob(item, model.JobDone)
	}
	runs := w.runs()[before:]
	if !strings.HasPrefix(runs[0], "subs") || slices.ContainsFunc(runs[1:5], func(run string) bool { return !strings.HasPrefix(run, "download") }) {
		t.Errorf("ran %q; want one search, then the downloads", runs)
	}
	for _, item := range videos {
		job := w.untilJob(item, model.JobNeedsUser)
		if job.Attempt != 3 || !strings.Contains(job.ErrorText, "stopped trying") {
			t.Errorf("after %d tries: %q", job.Attempt, job.ErrorText)
		}
	}
}

// A refusal of a subtitle file alone says nothing about downloads.
func TestRefusedSubtitleFileHoldsUpOnlySearches(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	_, downloads := w.searchAll(`fail "Unable to download video subtitles for 'en': HTTP Error 429: Too Many Requests"`)
	w.start()
	for _, item := range downloads {
		w.untilJob(item, model.JobDone)
	}
	pauses, err := w.store.SitePauses(t.Context())
	w.must(err)
	searches, err := w.store.SubtitlePauses(t.Context())
	w.must(err)
	if w.fake.Count("subs") != 1 || len(pauses) != 0 || len(searches) != 1 {
		t.Errorf("%d searches, paused %v and %v", w.fake.Count("subs"), pauses, searches)
	}
}

// One video that is always refused lets others go first, and is given up in the end.
func TestRefusedDownloadDoesNotHoldTheRest(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.schedule.sitePause = 50 * time.Millisecond
	w.queue.schedule.refused = []time.Duration{time.Second, 100 * time.Millisecond}
	items := w.backlog("bad", "d1", "d2")
	w.fake.OnDownload("bad", refuse)
	w.start()
	if job := w.untilJob(items[0], model.JobNeedsUser); job.Attempt != 3 || !strings.Contains(job.ErrorText, "stopped trying") {
		t.Errorf("after %d tries: %q", job.Attempt, job.ErrorText)
	}
	for _, item := range items[1:] {
		w.untilJob(item, model.JobDone)
	}
	if runs := w.runs(); len(runs) != 5 || runs[1] == "download bad" {
		t.Errorf("ran %q", runs)
	}
}

// After a search that was one of many the next one waits longer. Downloads and what someone asked for do not.
func TestManySearchesTakeTheirTime(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	videos, downloads := w.searchAll("none")
	w.queue.schedule.searchGaps = 1e6 // of a millisecond
	w.start()
	for _, item := range downloads {
		w.untilJob(item, model.JobDone)
	}
	if got := w.fake.Count("subs"); got != 1 {
		t.Errorf("%d searches in a row", got)
	}
	at := slices.IndexFunc(videos, func(item store.Item) bool { return w.job(item).State == model.JobQueued })
	w.must(w.queue.GetSubtitles(t.Context(), videos[at].ID, english))
	w.untilJob(videos[at], model.JobDone)
}

// A search whose video has gone ends by itself, whenever that shows, and the video can be downloaded again.
func TestSearchEndsWhenTheVideoIsGone(t *testing.T) {
	t.Parallel()
	for name, commands := range map[string]string{"before": "", "while it looks": writeSubs, "and it fails": refuse} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			item := w.filed("one")
			video := w.path("one", ".mkv")
			if commands == "" {
				w.must(os.Remove(video))
			}
			w.fake.OnSubs("one", `rm "`+video+`"; `+commands)
			w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
			w.untilJob(item, model.JobCancelled)
			now, err := w.store.GetItem(t.Context(), item.ID)
			if err != nil || now.State != model.ItemMissing {
				t.Errorf("the video is %s, %v", now.State, err)
			}
			w.again(w.fake.Video("example.test", "one", nil))
			w.untilJob(item, model.JobDone)
			w.wantFiled(item)
		})
	}
}

// Trouble with subtitles says nothing about whether a yt-dlp can download.
func TestSubtitlesDoNotJudgeYtdlp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.queue.schedule.soon = 0
	w.versions.bins = append(w.versions.bins, updater.Binary{Version: "2026.02.02", Path: w.fake.Bin("2026.02.02")})
	item := w.filed("one")
	w.fake.OnSubs("one", `fail "Unable to extract player"`)
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	w.untilJob(item, model.JobNeedsUser)
	if w.fake.Count("subs one 2026.02.02") != 2 || w.queue.trial.wantsSecondOpinion("2026.02.02", item.ID) {
		t.Errorf("ran %q; noted against it: %v", w.fake.Log(), w.queue.trial.wantsSecondOpinion("2026.02.02", item.ID))
	}
}

// Old videos that need a signed-in account rest their searches, and not the downloads of their show.
func TestSignInForSubtitlesDoesNotHoldTheShow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	names := []string{"a", "b", "c", "d", "e"}
	var links []any
	for _, name := range names {
		links = append(links, w.filmsVideo(name, time.Now()))
		w.fake.OnSubs(name, `[ -f "$D/open" ] || fail "Sign in to confirm your age"; none`)
	}
	show, _ := w.addShow(w.films(links...), Pick{What: PickAll}, false)
	w.start()
	w.untilHave(show, names...)
	_, err := w.queue.GetAllSubtitles(t.Context(), store.Shelf{ShowID: show.ID}, english)
	w.must(err)
	w.until("searches to rest", func() bool { pauses, err := w.store.SubtitlePauses(t.Context()); return err == nil && len(pauses) == 1 })
	if w.fake.Count("subs") != refusalsToHold || w.show(show.ID).LoginSite != "" {
		t.Errorf("%d searches; the show waits for %q", w.fake.Count("subs"), w.show(show.ID).LoginSite)
	}
	w.fake.Touch("open")
	w.must(w.queue.RetrySignIn(t.Context(), "youtube.com", false))
	w.until("the rest", func() bool { return w.fake.Count("subs") == refusalsToHold+len(names) })
}

// A library that goes away while its subtitles are fetched is waited for, and its video does not count as gone.
func TestSubtitlesWaitForTheLibrary(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.filed("one")
	away := w.library.Path + "-away"
	w.fake.OnSubs("one", writeSubs+`; mv "`+w.library.Path+`" "`+away+`"; mkdir "`+w.library.Path+`"`)
	w.must(w.queue.GetSubtitles(t.Context(), item.ID, english))
	w.untilJob(item, model.JobWaiting)
	if now, err := w.store.GetItem(t.Context(), item.ID); err != nil || now.State != model.ItemHave {
		t.Errorf("the video is %s, %v", now.State, err)
	}
	if left, err := filepath.Glob(filepath.Join(w.library.Path, "*")); err != nil || len(left) != 0 {
		t.Errorf("wrote %q where the disk belongs, %v", left, err)
	}
}
