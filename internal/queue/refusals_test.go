package queue

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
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
	w.until("every search to wait", func() bool {
		return !slices.ContainsFunc(videos, func(item store.Item) bool { return w.job(item).Refusals == 0 })
	})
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

// quickly makes all waits for further tries short.
func (w *world) quickly() {
	w.queue.schedule.sitePause = 10 * time.Millisecond
	w.queue.schedule.refused = []time.Duration{20 * time.Millisecond}
	w.queue.schedule.unknown = time.Millisecond
	w.queue.schedule.network = slices.Repeat([]time.Duration{time.Millisecond}, 5)
}

// A video that is refused again and again while the site serves others is given up in the end, and does not hold
// them up.
func TestRefusedDownloadDoesNotHoldTheRest(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.quickly()
	w.queue.schedule.refused = []time.Duration{100 * time.Millisecond}
	bad := w.backlog("bad", "d1", "d2")[0]
	w.fake.OnDownload("bad", refuse)
	w.start()
	for i := 0; w.job(bad).State != model.JobNeedsUser; i++ {
		if i == 30 {
			t.Fatal("it is never given up")
		}
		w.untilJob(w.add(w.fake.Video("example.test", fmt.Sprintf("new%d", i), nil)), model.JobDone)
	}
	job := w.job(bad)
	if job.OwnRefusals != maxOwnRefusals || job.Attempt != 0 || !strings.Contains(job.ErrorText, "stopped trying") {
		t.Errorf("%d refusals of its own, %d attempts: %q", job.OwnRefusals, job.Attempt, job.ErrorText)
	}
}

// Several videos that are always refused do not take every turn between them.
func TestManyRefusedDownloadsLeaveATurn(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.quickly()
	w.queue.schedule.sitePause = 100 * time.Millisecond
	w.queue.schedule.refused = []time.Duration{110 * time.Millisecond}
	items := w.backlog("b1", "b2", "b3", "good")
	for _, bad := range []string{"b1", "b2", "b3"} {
		w.fake.OnDownload(bad, refuse)
	}
	w.start()
	w.untilJob(items[3], model.JobDone)
	if runs := w.runs(); !slices.Equal(runs[:4], []string{"download b1", "download b2", "download b3", "download good"}) {
		t.Errorf("ran %q", runs)
	}
}

// Refusals do not use up the tries of other failures, nor the other way round, and a site that refuses everything
// is waited for.
func TestRefusalsCountApart(t *testing.T) {
	t.Parallel()
	const slow, odd = `fail "The read operation timed out"`, `fail "Something nobody has seen before"`
	for name, before := range map[string][]string{
		"a refusal, then something unknown": {refuse, odd},
		"four time-outs, then a refusal":    {slow, slow, slow, slow, refuse},
		"four refusals, then two time-outs": {refuse, refuse, refuse, refuse, slow, slow},
		"a long refusal":                    slices.Repeat([]string{refuse}, 12),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.quickly()
			commands := `case $(grep -c "^download one" "$D/log") in`
			for i, command := range before {
				commands += fmt.Sprintf("\n%d) %s ;;", i+1, command)
			}
			link := w.fake.Video("example.test", "one", nil)
			w.fake.OnDownload("one", commands+"\nesac")
			w.start()
			w.untilJob(w.add(link), model.JobDone)
			if got := w.fake.Count("download one"); got != len(before)+1 {
				t.Errorf("%d tries, want %d", got, len(before)+1)
			}
		})
	}
}

// The languages that did not come are on record, also when dlish is killed before it could note why.
func TestSomeLanguagesDoNotCome(t *testing.T) {
	t.Parallel()
	for at, want := range map[string]store.MissingSubtitles{
		"":          {None: []string{"de"}, Lost: []string{"fr"}},
		"journal 1": {Lost: []string{"de", "fr"}},
	} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			item := w.filed("one")
			w.must(w.stop())
			w.fake.OnSubs("one", writeSubs+"; touch media.fr.srt; echo '[info] one: Downloading subtitles: en, fr'")
			w.must(w.queue.GetSubtitles(t.Context(), item.ID, store.Subtitles{Langs: []string{"en", "fr", "de"}}))
			if at != "" && !w.crash(at) {
				t.Fatal("this stage was never reached")
			}
			w.open(w.dir)
			w.start()
			w.untilJob(item, model.JobDone)
			if got, err := w.store.ListMissingSubtitles(t.Context(), item.ID); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("missing %+v, %v; want %+v", got, err, want)
			}
		})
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

func TestStoppedAfterARefusal(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{errPaused, errStopping} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			ctx := t.Context()
			item := w.backlog("a")[0]
			job, err := w.store.ClaimJob(ctx, lease, "test", store.Skip{})
			w.must(err)
			runCtx, cancel := context.WithCancelCause(ctx)
			r := &run{ctx: runCtx, job: job, item: item}
			refusal := &ytdlp.Error{Class: model.ErrRateLimited, Message: "Too many requests."}
			cancel(cause)
			before := time.Now().Truncate(time.Millisecond)
			w.queue.record(ctx, r, refusal)
			pauses, err := w.store.SitePauses(ctx)
			w.must(err)
			got, err := w.store.GetJob(ctx, job.ID)
			w.must(err)
			if pauses[job.Site].Before(before.Add(w.queue.schedule.sitePause)) || got.Refusals != 1 ||
				got.RunAfter.Before(before.Add(w.queue.schedule.refused[0])) {
				t.Errorf("site waits until %v, job %s, %d refusals, due %v", pauses[job.Site], got.State, got.Refusals, got.RunAfter)
			}
		})
	}
}
