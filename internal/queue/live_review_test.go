package queue

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

func TestRecordingAnswers(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	ctx := t.Context()
	w.must(w.store.SaveWebhook(ctx, store.Webhook{Address: "https://example.test", Format: "json", Problems: true, Videos: true}))
	h, err := w.store.Webhook(ctx)
	w.must(err)
	notice := func(want string) {
		t.Helper()
		n, e := w.store.NextNotice(ctx, h, time.Now().Add(time.Hour))
		w.must(e)
		if n.Event != want || n.Count > 1 {
			t.Fatalf("want %q, got %+v", want, n)
		}
	}
	start := time.Now().Add(-3 * time.Hour)
	item := w.record(w.stream("a", "is_live", dashLive, start))
	w.fake.OnDownload("a", writeParts+`fail "server returned 503"`)
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	retry := func(state model.JobState) {
		t.Helper()
		w.must(w.queue.Retry(ctx, j.ID))
		w.untilJob(item, state)
	}
	notice("")
	item, err = w.store.GetItem(ctx, item.ID)
	w.must(err)
	item.Media.Recording.LastOdd = time.Now().Add(-61 * time.Minute)
	item.Media.Recording.OddCount = 5
	w.must(w.store.UpdateItemMedia(ctx, item.ID, item.Media))
	w.fake.OnProbe("a", `fail "Unable to connect to proxy: Connection refused"`)
	retry(model.JobWaiting)
	w.fake.OnProbe("a", "")
	w.stream("a", "post_live", "m3u8_native", start)
	retry(model.JobWaiting)
	w.stream("a", "post_live", "http_dash_segments", start)
	w.fake.OnDownload("a", `fail "server returned 503"`)
	retry(model.JobWaiting)
	w.fake.OnDownload("a", `exit 0`)
	retry(model.JobWaiting)
	notice("")
	w.fake.OnDownload("a", `fail "Sign in to confirm"`)
	retry(model.JobNeedsUser)
	notice("problem")
	w.stream("a", "was_live", "https", start)
	retry(model.JobDone)
	notice("video")
	item, err = w.store.GetItem(ctx, item.ID)
	w.must(err)
	if !item.Media.Partial {
		t.Fatal("3 of 12 pieces filed without a warning")
	}
}

func TestRecordingFirstAnswer(t *testing.T) {
	w := newWorld(t)
	item := w.record(w.stream("a", "is_upcoming", dashLive, time.Now().Add(-time.Minute)))
	w.stream("a", "is_live", "m3u8_native", time.Now())
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	w.fake.OnProbe("a", `fail "This video is private"`)
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.untilJob(item, model.JobWaiting)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if got.Media.Recording.GoneCount != 1 {
		t.Fatal(got.Media.Recording)
	}
	got.Media.Recording.GoneSince = time.Now().Add(-31 * time.Minute)
	w.must(w.store.UpdateItemMedia(t.Context(), item.ID, got.Media))
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.untilJob(item, model.JobWaiting)
	w.fake.OnProbe("a", `fail "This event was cancelled"`)
	w.must(w.queue.Retry(t.Context(), j.ID))
	if final := w.untilJob(item, model.JobNeedsUser); !strings.Contains(final.ErrorText, "cancelled") {
		t.Fatal(final)
	}
}

func TestRecordingPrivateBefore(t *testing.T) {
	w := newWorld(t)
	item := w.record(w.stream("a", "is_upcoming", dashLive, time.Now().Add(-100*24*time.Hour)))
	w.fake.OnProbe("a", `fail "This video is private"`)
	w.start()
	j := w.untilJob(item, model.JobNeedsUser)
	if !strings.Contains(j.ErrorText, "three days") {
		t.Fatal(j)
	}
}

func TestRecordingShareHiccup(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.queue.schedule.live = []time.Duration{100 * time.Millisecond}
	w.fake.OnDownload("a", writeParts+`fail "server returned 503"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now()))
	w.queue.space = func(string) (int64, int64, error) {
		if w.fake.Count("download a") >= 2 {
			return 0, 0, errors.New("input/output error")
		}
		return 1 << 40, 0, nil
	}
	w.start()
	w.until("disk error retried", func() bool { return w.job(item).Attempt >= 4 })
	if w.job(item).State == model.JobNeedsUser {
		t.Fatal(w.job(item))
	}
}

func TestRecordingUpdate(t *testing.T) {
	w := newWorld(t)
	w.queue.updates.checked = time.Now().Add(-2 * failuresCheckEvery)
	w.versions.next = &updater.Binary{Version: "2026.02.02", Path: w.fake.Bin("2026.02.02")}
	w.fake.OnDownload("a", `[ "$V" = 2026.02.02 ] || fail "Unable to extract player"
 fail "Sign in to confirm"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now()))
	w.start()
	w.untilJob(item, model.JobNeedsUser)
	if w.versions.Status().Current != "2026.02.02" {
		t.Fatal(w.fake.Log())
	}
}

func TestRecordingDiscardStuck(t *testing.T) {
	w := newWorld(t)
	hold, entered := make(chan struct{}), make(chan struct{}, 1)
	w.queue.schedule.discard = 200 * time.Millisecond
	w.queue.space = func(string) (int64, int64, error) { entered <- struct{}{}; <-hold; return 1 << 40, 0, nil }
	item := w.record(w.stream("a", "is_live", dashLive, time.Now()))
	w.start()
	defer close(hold)
	<-entered
	id := w.job(item).ID
	answered := make(chan error, 1)
	go func() { answered <- w.queue.Cancel(t.Context(), id) }()
	select {
	case err := <-answered:
		if err == nil || !strings.Contains(err.Error(), "Try again") {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel held the queue")
	}
	w.must(w.queue.Pause(t.Context()))
	if w.job(item).State == model.JobCancelled {
		t.Fatal("discarded after timeout")
	}
}
