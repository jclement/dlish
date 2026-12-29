package queue

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func interruptedStream(t *testing.T, w *world) store.Item {
	t.Helper()
	w.fragments()
	w.queue.schedule.live = []time.Duration{time.Minute}
	w.fake.OnDownload("a", writeParts+`fail "server returned 503"`)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Hour)))
	w.start()
	w.untilJob(item, model.JobWaiting)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	return got
}

func TestRecordingSlotAfterRestart(t *testing.T) {
	w := newWorld(t)
	a := interruptedStream(t, w)
	w.must(w.stop())
	w.must(w.store.Close())
	w.open(w.dir)
	w.fake.OnDownload("b", blockLive)
	b := w.record(w.stream("b", "is_live", dashLive, time.Now()))
	ordinary := w.add(w.fake.Video("example.test", "ordinary", nil))
	w.start()
	w.untilJob(ordinary, model.JobDone)
	if w.job(b).State != model.JobQueued || w.fake.Count("download b") != 0 {
		t.Fatal("second stream took the slot during a retry", w.fake.Log())
	}
	w.fake.OnDownload("a", `fail "Sign in to confirm"`)
	w.must(w.queue.Retry(t.Context(), w.job(a).ID))
	w.untilJob(a, model.JobNeedsUser)
	w.untilJob(b, model.JobRunning)
}

func TestRecordingNoRoomToJoin(t *testing.T) {
	w := newWorld(t)
	a := interruptedStream(t, w)
	w.queue.control.Lock()
	w.queue.space = func(string) (int64, int64, error) { return 1, 0, nil }
	w.queue.control.Unlock()
	w.must(w.queue.StopAndKeep(t.Context(), w.job(a).ID))
	j := w.untilJob(a, model.JobWaiting)
	if j.ErrorClass != model.ErrDiskFull || time.Until(j.RunAfter).Round(time.Minute) != 5*time.Minute {
		t.Fatal(j)
	}
	if !liveExists(filepath.Join(w.parts(a), "media.f134.mp4.part")) {
		t.Fatal("lost parts")
	}
}

func TestRecordingUnreadablePastLimit(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	a := interruptedStream(t, w)
	w.must(w.store.SaveWebhook(ctx, store.Webhook{Address: "https://example.test", Format: "json", Problems: true}))
	a.Media.Recording.Until = time.Now().Add(-48 * time.Hour)
	w.must(w.store.UpdateItemMedia(ctx, a.ID, a.Media))
	w.must(os.WriteFile(filepath.Join(w.parts(a), "formats"), []byte("{broken"), 0600))
	w.must(w.queue.Retry(ctx, w.job(a).ID))
	w.until("job settled", func() bool { j := w.job(a); return j.State == model.JobNeedsUser || j.State == model.JobWaiting })
	if j := w.job(a); j.State != model.JobNeedsUser {
		t.Fatal(j)
	}
	h, err := w.store.Webhook(ctx)
	w.must(err)
	n, err := w.store.NextNotice(ctx, h, time.Now().Add(time.Hour))
	w.must(err)
	if n.Event != "problem" || n.Count != 1 {
		t.Fatal(n)
	}
}

func TestRecordingUnknownStart(t *testing.T) {
	w := newWorld(t)
	link := w.fake.Video("example.test", "a", map[string]any{"live_status": "is_upcoming"})
	p, err := w.queue.Probe(t.Context(), link)
	w.must(err)
	a := w.record(*p.Media)
	w.start()
	w.untilJob(a, model.JobWaiting)
	got, err := w.store.GetItem(t.Context(), a.ID)
	w.must(err)
	if !got.Media.StartsAt.IsZero() {
		t.Fatalf("invented a start time of %v", got.Media.StartsAt)
	}
}

func TestRecordingDiskFailure(t *testing.T) {
	w := newWorld(t)
	a := interruptedStream(t, w)
	w.queue.control.Lock()
	w.queue.space = func(string) (int64, int64, error) { return 0, 0, errors.New("permission denied") }
	w.queue.control.Unlock()
	w.must(w.queue.Retry(t.Context(), w.job(a).ID))
	j := w.untilJob(a, model.JobWaiting)
	if j.ErrorText != "permission denied" {
		t.Fatal(j)
	}
	ctx := t.Context()
	got, err := w.store.GetItem(ctx, a.ID)
	w.must(err)
	if got.Media.Recording.LocalSince.IsZero() {
		t.Fatal("forgot when the disk stopped answering")
	}
	got.Media.Recording.LocalSince = time.Now().Add(-24 * time.Hour)
	w.must(w.store.UpdateItemMedia(ctx, a.ID, got.Media))
	w.must(w.queue.Retry(ctx, j.ID))
	w.untilJob(a, model.JobNeedsUser)
}
