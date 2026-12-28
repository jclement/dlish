package queue

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func (w *world) parts(item store.Item) string {
	dir, err := filing.PrepareStaging(w.library, w.job(item).ID, item.Media)
	w.must(err)
	return filepath.Join(dir, "tracks")
}
func liveExists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestRecordNoData(t *testing.T) {
	w := newWorld(t)
	w.fake.OnDownload("quiet", `touch "$D/begun"`+"\n"+blockLive)
	item := w.record(w.stream("quiet", "is_live", dashLive, time.Now()))
	w.start()
	w.until("begun", func() bool { return liveExists(filepath.Join(w.fake.Dir, "begun")) })
	id := w.job(item).ID
	if w.queue.StopAndKeep(t.Context(), id) == nil {
		t.Fatal("nothing to keep")
	}
	w.must(w.queue.Cancel(t.Context(), id))
	w.untilJob(item, model.JobCancelled)
}

func TestRecordRestartOtherFormats(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("a", writeParts+blockLive)
	start := time.Now().Add(-time.Minute)
	item := w.record(w.stream("a", "is_live", dashLive, start))
	w.start()
	w.until("tracks", func() bool { return liveExists(filepath.Join(w.fake.Dir, "growing")) })
	w.must(w.stop())
	w.must(w.store.Close())
	w.open(w.dir)
	w.stream("a", "is_live", "m3u8_native", start) // one answer without the two tracks, stream goes on
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	if !liveExists(filepath.Join(w.parts(item), "media.f134.mp4.part")) {
		t.Fatal("lost recording")
	}
	w.must(w.queue.StopAndKeep(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
}

func TestRecordExitZeroWhileLive(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("a", writeParts+"sleep 1.5; mv media.f134.mp4.part media.f134.mp4; mv media.f140.mp4.part media.f140.mp4; rm *.ytdl; exit 0")
	item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Minute)))
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	if w.fake.Count("probe a") < 3 {
		t.Fatal("did not check whether live")
	}
	w.fake.OnDownload("a", `
 for id in 134 140; do
 test -s media.f$id.mp4.part && grep -q '"index":3' media.f$id.mp4.ytdl || fail "lost checkpoint"
 done
 touch "$D/resumed"
 `+blockLive)
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.until("resume", func() bool { return liveExists(filepath.Join(w.fake.Dir, "resumed")) })
}

func TestRecordCookies(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("a", writeParts+`fail "Sign in to confirm. Use --cookies"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Minute)))
	w.start()
	j := w.untilJob(item, model.JobNeedsUser)
	parts := w.parts(item)
	if w.queue.Cancel(t.Context(), j.ID) == nil || !liveExists(filepath.Join(parts, "media.f134.mp4.part")) {
		t.Fatal("unconfirmed discard")
	}
	w.fake.OnDownload("a", blockLive)
	w.must(w.queue.RetrySignIn(t.Context(), "example.test", true))
	w.until("continued", func() bool { return w.fake.Count("download a") == 2 })
}

func TestRecordFailures(t *testing.T) {
	for name, words := range map[string]string{"network": "server returned 503", "odd": "something new", "limited": "HTTP Error 429"} {
		w := newWorld(t)
		w.fragments()
		w.fake.OnDownload("a", writeParts+"sleep 0.1; fail '"+words+"'")
		item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Minute)))
		w.start()
		j := w.untilJob(item, model.JobWaiting)
		pauses, err := w.store.SitePauses(t.Context())
		w.must(err)
		if name == "limited" {
			if time.Until(pauses["example.test"]) < 9*time.Minute || len(pauses) != 1 {
				t.Fatal(pauses)
			}
		} else if j.Attempt != 0 || time.Until(j.RunAfter) > 5*time.Second {
			t.Fatal(j)
		}
		w.must(w.stop())
	}
}

func TestRecordJoinLeftover(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("a", writeParts+`mv media.f134.mp4.part media.f134.mp4; mv media.f140.mp4.part media.f140.mp4; sed 's/is_live/was_live/' "$D/a.json" > "$D/new"; mv "$D/new" "$D/a.json"; exit 0`)
	ff := w.queue.Runner.FFmpeg
	w.queue.Runner.FFmpeg = filepath.Join(w.dir, "missing")
	w.queue.schedule.unknown = time.Millisecond
	item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Minute)))
	w.start()
	j := w.untilJob(item, model.JobNeedsUser)
	parts := w.parts(item)
	left := filepath.Join(parts, "join-123") // as a kill during the join leaves it
	w.must(os.WriteFile(left, []byte(strings.Repeat("x", 1000)), 0o600))
	w.queue.Runner.FFmpeg = ff
	w.queue.space = func(string) (int64, int64, error) {
		if liveExists(left) {
			return 10, 0, nil // it takes the room that was kept for joining
		}
		return 1 << 40, 0, nil
	}
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
}

func TestRecordNeverStarts(t *testing.T) {
	w := newWorld(t)
	m := w.stream("a", "is_upcoming", dashLive, time.Now().Add(-90*24*time.Hour))
	item := w.record(m)
	w.start()
	j := w.untilJob(item, model.JobNeedsUser)
	if !strings.Contains(j.ErrorText, "three days") {
		t.Fatal(j)
	}
}

func TestRecordStallAndRetry(t *testing.T) {
	w := newWorld(t)
	w.queue.schedule.stall = time.Millisecond
	w.queue.schedule.live = []time.Duration{time.Millisecond}
	w.fake.OnDownload("a", `if [ ! -e "$D/stalled" ]; then touch "$D/stalled"; while :; do sleep .1; done; fi
 fail "something new"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now()))
	w.start()
	w.until("retry beyond normal limit", func() bool { return w.fake.Count("download a") > maxAttempts })
	w.must(w.stop())
	w.fragments()
	w.fake.OnDownload("a", writeParts+`fail "something new"`)
	w.must(w.store.Close())
	w.open(w.dir)
	w.start()
	w.until("new progress", func() bool { n, e := RecordedBytes(w.library, w.job(item).ID, item.Media); return e == nil && n > 0 })
	j := w.untilJob(item, model.JobWaiting)
	if j.Attempt != 0 || time.Until(j.RunAfter) > 5*time.Second {
		t.Fatal(j)
	}
	n, err := RecordedBytes(w.library, j.ID, item.Media)
	w.must(err)
	if n == 0 || w.queue.Discard(t.Context(), j.ID, n-1) == nil {
		t.Fatal("stale confirmation")
	}
	w.must(w.queue.Discard(t.Context(), j.ID, n))
	w.untilJob(item, model.JobCancelled)
}

func TestRecordSitePause(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("a", writeParts+`fail "HTTP Error 429"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now()))
	w.must(w.store.PauseSite(t.Context(), "example.test", time.Now().Add(time.Hour)))
	w.start()
	other := w.add(w.fake.Video("other.test", "other", nil))
	w.untilJob(other, model.JobDone)
	if w.job(item).State != model.JobQueued {
		t.Fatal("ignored site pause")
	}
	w.must(w.queue.Retry(t.Context(), w.job(item).ID))
	j := w.untilJob(item, model.JobWaiting)
	ordinary := w.add(w.fake.Video("example.test", "ordinary", nil))
	w.must(w.queue.StopAndKeep(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
	if w.job(ordinary).State != model.JobQueued || w.fake.Count("subs a") != 0 {
		t.Fatal("local join did not respect pause", w.fake.Log())
	}
}

func TestRecordLateTurn(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("first", blockLive)
	first := w.record(w.stream("first", "is_live", dashLive, time.Now()))
	w.start()
	w.until("in use", w.queue.Recording)
	w.fake.OnDownload("later", writeParts+blockLive)
	item := w.record(w.stream("later", "is_live", dashLive, time.Now()))
	w.stream("later", "is_live", dashLive, time.Now().Add(-13*time.Hour))
	w.must(w.queue.Cancel(t.Context(), w.job(first).ID))
	w.until("late capture", func() bool { return liveExists(filepath.Join(w.fake.Dir, "growing")) })
	w.must(w.queue.StopAndKeep(t.Context(), w.job(item).ID))
	w.untilJob(item, model.JobDone)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !got.Media.Partial || !got.Media.Recording.Late {
		t.Fatal(got)
	}
}

func TestRecordGoneFragment(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	proxy := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Host != "cdn.test" || r.URL.Path != "/v" {
			t.Errorf("unexpected request %s", r.URL)
		}
		if r.URL.Query().Get("sq") == "4" {
			_, _ = rw.Write([]byte("next"))
			return
		}
		rw.WriteHeader(http.StatusGone)
	}))
	defer proxy.Close()
	w.queue.Runner.ProxyURL = proxy.URL
	m := w.stream("a", "is_live", dashLive, time.Now().Add(-time.Hour))
	path := filepath.Join(w.fake.Dir, "a.json")
	data, err := os.ReadFile(path)
	w.must(err)
	w.must(os.WriteFile(path, []byte(strings.NewReplacer("Fake", "Youtube", "https://cdn.test", "http://cdn.test").Replace(string(data))), 0600))
	m.Extractor = "youtube"
	item := w.record(m)
	w.fake.OnDownload("a", writeParts+`fail "HTTP Error 410"`)
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	item, err = w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	at := &item.Media.Recording.Stalled[0]
	if at.Index != 3 || at.Tries != 1 || item.Media.Partial {
		t.Fatal(item.Media.Recording)
	}
	at.Since = time.Now().Add(-6 * time.Minute)
	at.Tries = 3
	w.must(w.store.UpdateItemMedia(t.Context(), item.ID, item.Media))
	w.fake.OnDownload("a", `grep -q '"index":4' media.f134.mp4.ytdl && grep -q '"index":3' media.f140.mp4.ytdl && touch "$D/one"
 `+blockLive)
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.until("one missing piece", func() bool { return liveExists(filepath.Join(w.fake.Dir, "one")) })
	w.must(w.queue.StopAndKeep(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
	item, err = w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !item.Media.Partial {
		t.Fatal("missing piece not reported")
	}
}

func TestRecordWaits(t *testing.T) {
	for attempt, delay := range []time.Duration{5 * time.Second, 15 * time.Second, time.Minute, 2 * time.Minute, 2 * time.Minute} {
		v := defaultSchedule.liveWait(failed{}, attempt, false, time.Now())
		if time.Until(v.RunAfter).Round(time.Second) != delay {
			t.Fatal(v)
		}
	}
	v := defaultSchedule.liveWait(failed{class: model.ErrRateLimited, detail: "Retry-After: 127"}, 7, false, time.Now())
	if time.Until(v.pauseSite).Round(time.Second) != 127*time.Second {
		t.Fatal(v)
	}
}

func TestRecordOddAnswers(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	start := time.Now().Add(-2 * time.Hour)
	item := w.record(w.stream("odd", "is_live", dashLive, start))
	w.fake.OnDownload("odd", writeParts+`fail "server returned 503"`)
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	for _, response := range []string{
		`fail "This video is unavailable"`,
		`sed 's/is_live/is_upcoming/' "$D/odd.json"; exit 0`,
		`sed 's/release_timestamp/no_start/' "$D/odd.json"; exit 0`,
		`sed 's/live_status/no_status/' "$D/odd.json"; exit 0`,
	} {
		w.fake.OnProbe("odd", response)
		w.must(w.queue.Retry(t.Context(), j.ID))
		w.untilJob(item, model.JobWaiting)
		if w.fake.Count("download odd") != 1 {
			t.Fatal(w.fake.Log())
		}
	}
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if got.Media.Recording.OddCount != 4 {
		t.Fatal("no first failure time")
	}
	got.Media.Recording.OddCount = 5
	got.Media.Recording.OddFor = time.Hour
	w.must(w.store.UpdateItemMedia(t.Context(), item.ID, got.Media))
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
	got, err = w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !got.Media.Partial {
		t.Fatal("missing warning")
	}
}
