package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const lease = time.Minute

func claim(t *testing.T, s *Store) Job {
	t.Helper()
	job, err := s.ClaimJob(t.Context(), lease, "2026.12.26", Skip{})
	must(t, err)
	return job
}

func wantNoJob(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.ClaimJob(t.Context(), lease, "", Skip{})
	wantErr(t, err, ErrNoJob)
}

func wantState(t *testing.T, s *Store, id int64, want model.JobState) Job {
	t.Helper()
	job, err := s.GetJob(t.Context(), id)
	must(t, err)
	if job.State != want {
		t.Fatalf("job %d is %s, want %s", id, job.State, want)
	}
	return job
}

func TestClaimOrder(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	add := func(id, site string, priority int, after time.Duration) int64 {
		job, _, err := s.EnqueueJob(ctx, NewJob{ItemID: addItem(t, s, id, boxingDay).ID, Site: site, Priority: priority, RunAfter: boxingDay.Add(after)})
		must(t, err)
		return job.ID
	}
	backfill := add("backfill", "a.com", 0, 0)
	urgent := add("urgent", "a.com", 5, 0)
	later := add("later", "b.com", 9, time.Hour)
	other := add("other", "c.com", 0, 0)

	first, second := claim(t, s), claim(t, s)
	if first.ID != urgent || second.ID != other { // backfill waits for its site
		t.Fatalf("claimed %d then %d", first.ID, second.ID)
	}
	if first.State != model.JobRunning || !first.LeaseUntil.Equal(boxingDay.Add(lease)) || first.YtdlpVersion != "2026.12.26" {
		t.Errorf("claimed job = %+v", first)
	}
	wantNoJob(t, s)
	must(t, s.CompleteJob(ctx, first, 1, nil))
	if got := claim(t, s); got.ID != backfill {
		t.Errorf("then claimed %d", got.ID)
	}
	c.advance(time.Hour)
	if got := claim(t, s); got.ID != later {
		t.Errorf("after an hour claimed %d", got.ID)
	}
}

func TestOneOpenJobPerItem(t *testing.T) {
	s, _ := openTest(t)
	item := addItem(t, s, "a", boxingDay)
	job := enqueue(t, s, item.ID, "a.com")
	again, created, err := s.EnqueueJob(t.Context(), NewJob{ItemID: item.ID, Site: "a.com"})
	must(t, err)
	if created || again.ID != job.ID {
		t.Errorf("second job %d, created %v", again.ID, created)
	}
	must(t, s.CancelJob(t.Context(), job.ID))
	enqueue(t, s, item.ID, "a.com")
}

func TestExpiredLeaseGoesBackToTheQueue(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	enqueue(t, s, addItem(t, s, "a", boxingDay).ID, "a.com")
	stalled := claim(t, s)
	c.advance(lease / 2)
	must(t, s.RenewLease(ctx, &stalled, lease))
	c.advance(lease / 2)
	if count, err := s.RecoverJobs(ctx); err != nil || count != 0 {
		t.Fatalf("recovered %d renewed jobs, %v", count, err)
	}
	c.advance(lease)
	if count, err := s.RecoverJobs(ctx); err != nil || count != 1 {
		t.Fatalf("recovered %d, %v", count, err)
	}
	current := claim(t, s)
	if current.ID != stalled.ID || current.Attempt != 1 {
		t.Fatalf("claimed %+v", current)
	}
	// The stalled worker wakes up. Nothing it does may touch the new worker's job.
	wantErr(t, s.RenewLease(ctx, &stalled, lease), ErrLeaseLost)
	wantErr(t, s.FailJob(ctx, stalled, Failure{}), ErrLeaseLost)
	wantErr(t, s.CompleteJob(ctx, stalled, 1, nil), ErrLeaseLost)
	wantErr(t, s.FilingJournal(stalled).Save(ctx, []byte("x")), ErrLeaseLost)
	must(t, s.RenewLease(ctx, &current, lease))
	if item, _ := s.GetItem(ctx, current.ItemID); item.State != model.ItemWanted {
		t.Errorf("item is %s", item.State)
	}
}

func TestFailAndRetry(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	id := enqueue(t, s, addItem(t, s, "a", boxingDay).ID, "a.com").ID

	must(t, s.FailJob(ctx, claim(t, s), Failure{Class: model.ErrNetwork, Text: "timed out", RunAfter: boxingDay.Add(time.Minute)}))
	job := wantState(t, s, id, model.JobWaiting)
	if job.Attempt != 1 || job.ErrorClass != model.ErrNetwork || job.ErrorText != "timed out" {
		t.Errorf("job = %+v", job)
	}
	wantNoJob(t, s)
	c.advance(time.Minute)
	must(t, s.FailJob(ctx, claim(t, s), Failure{Class: model.ErrRateLimited, RunAfter: c.read(), KeepAttempts: true}))
	if job = wantState(t, s, id, model.JobWaiting); job.Attempt != 1 {
		t.Errorf("a rate limit used up an attempt: %d", job.Attempt)
	}
	must(t, s.FailJob(ctx, claim(t, s), Failure{Class: model.ErrNeedsLogin}))
	wantState(t, s, id, model.JobNeedsUser)
	wantNoJob(t, s)
	must(t, s.RetryJob(ctx, id))
	if job = claim(t, s); job.Attempt != 0 {
		t.Errorf("attempts after a retry = %d", job.Attempt)
	}
	wantErr(t, s.RetryJob(ctx, id), ErrNotFound) // already running
}

func TestCompleteAndCancel(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	enqueue(t, s, item.ID, "a.com")
	job := claim(t, s)
	journal := s.FilingJournal(job)
	if entry, err := journal.Load(ctx); entry != nil || err != nil {
		t.Fatalf("empty journal = %q, %v", entry, err)
	}
	for _, want := range []string{"one", "two"} {
		must(t, journal.Save(ctx, []byte(want)))
		if entry, err := journal.Load(ctx); string(entry) != want || err != nil {
			t.Fatalf("journal = %q, %v", entry, err)
		}
	}
	wantErr(t, s.CancelJob(ctx, job.ID), ErrFiling)

	files := []File{{LibraryID: 2, Path: "a/v.mkv", Kind: "media", Size: 9, ProfileID: 1}, {LibraryID: 2, Path: "a/v.nfo", Kind: "nfo", Size: 3}}
	must(t, s.CompleteJob(ctx, job, 2, files))
	wantState(t, s, job.ID, model.JobDone)
	got, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	if fmt.Sprint(got) != fmt.Sprint(files) {
		t.Errorf("files = %+v", got)
	}
	if item, _ = s.GetItem(ctx, item.ID); item.State != model.ItemHave || item.Route.LibraryID != 2 {
		t.Errorf("item = %+v", item)
	}
	if entry, _ := journal.Load(ctx); entry != nil {
		t.Error("the journal outlived the job")
	}
	wantErr(t, s.CancelJob(ctx, job.ID), ErrNotFound)

	// A path recorded twice is an error, and the failed attempt leaves everything as it was.
	second := addItem(t, s, "b", boxingDay)
	enqueue(t, s, second.ID, "a.com")
	job = claim(t, s)
	must(t, s.FilingJournal(job).Save(ctx, []byte("x")))
	wantErr(t, s.CompleteJob(ctx, job, 2, append(slices.Clone(files), files[0])), ErrDuplicate)
	wantState(t, s, job.ID, model.JobRunning)
	// Filing that failed for good can be given up.
	must(t, s.FailJob(ctx, job, Failure{Class: model.ErrUnknown, Text: "a different file already has this name"}))
	must(t, s.CancelJob(ctx, job.ID))
	if entry, _ := s.FilingJournal(job).Load(ctx); entry != nil {
		t.Error("the journal outlived a cancelled job")
	}
}

func TestCancelledJobStopsItsWorker(t *testing.T) {
	s, _ := openTest(t)
	enqueue(t, s, addItem(t, s, "a", boxingDay).ID, "a.com")
	job := claim(t, s)
	must(t, s.CancelJob(t.Context(), job.ID))
	wantErr(t, s.RenewLease(t.Context(), &job, lease), ErrLeaseLost)
	wantErr(t, s.FilingJournal(job).Save(t.Context(), []byte("x")), ErrLeaseLost)
	jobs, err := s.ListJobs(t.Context(), 10, model.JobCancelled, model.JobDone)
	must(t, err)
	if len(jobs) != 1 {
		t.Errorf("jobs = %+v", jobs)
	}
}

// Many workers at once: every job runs exactly once, and never two on one site.
func TestConcurrentWorkers(t *testing.T) {
	s, _ := openTest(t)
	const sites, perSite, workers = 3, 6, 8
	for i := range sites * perSite {
		enqueue(t, s, addItem(t, s, fmt.Sprint(i), boxingDay).ID, fmt.Sprintf("site%d.com", i%sites))
	}
	var mu sync.Mutex
	running, done := map[string]int{}, map[int64]int{}
	work := func() error {
		for {
			job, err := s.ClaimJob(context.Background(), lease, "", Skip{})
			if errors.Is(err, ErrNoJob) {
				mu.Lock()
				finished := len(done) == sites*perSite
				mu.Unlock()
				if finished {
					return nil
				}
				time.Sleep(time.Millisecond)
				continue
			}
			if err != nil {
				return err
			}
			mu.Lock()
			running[job.Site]++
			if running[job.Site] > 1 {
				t.Errorf("two jobs on %s", job.Site)
			}
			mu.Unlock()
			time.Sleep(time.Millisecond)
			mu.Lock()
			running[job.Site]--
			mu.Unlock()
			if err := s.CompleteJob(context.Background(), job, 1, nil); err != nil {
				return err
			}
			mu.Lock()
			done[job.ID]++
			mu.Unlock()
		}
	}
	var wait sync.WaitGroup
	for range workers {
		wait.Go(func() {
			if err := work(); err != nil {
				t.Error(err)
			}
		})
	}
	finished := make(chan struct{})
	go func() { wait.Wait(); close(finished) }()
	select {
	case <-finished:
	case <-time.After(30 * time.Second):
		t.Fatal("the queue did not drain")
	}
	for id, count := range done {
		if count != 1 {
			t.Errorf("job %d ran %d times", id, count)
		}
	}
}

func TestSitesCanBePausedOrLeftOut(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	first := enqueue(t, s, addItem(t, s, "a", boxingDay).ID, "a.test")
	enqueue(t, s, addItem(t, s, "b", boxingDay).ID, "b.test")

	must(t, s.PauseSite(ctx, "a.test", clock.read().Add(time.Hour)))
	must(t, s.PauseSite(ctx, "a.test", clock.read().Add(time.Minute))) // never shortens
	pauses, err := s.SitePauses(ctx)
	must(t, err)
	if len(pauses) != 1 || !pauses["a.test"].Equal(clock.read().Add(time.Hour)) {
		t.Errorf("pauses = %v", pauses)
	}
	_, err = s.ClaimJob(ctx, time.Minute, "", Skip{Sites: []string{"b.test", "c.test"}})
	wantErr(t, err, ErrNoJob)

	must(t, s.RetryJob(ctx, first.ID)) // a person asked, so the pause ends
	job, err := s.ClaimJob(ctx, time.Minute, "", Skip{Sites: []string{"b.test"}})
	must(t, err)
	if job.ID != first.ID {
		t.Errorf("claimed job %d", job.ID)
	}
}

func TestReturnAndTakeOver(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	profiles, err := s.ListProfiles(ctx)
	must(t, err)
	_, _, err = s.EnqueueJob(ctx, NewJob{ItemID: addItem(t, s, "a", boxingDay).ID, Site: "a.test", ProfileID: profiles[1].ID})
	must(t, err)
	job := claim(t, s)
	must(t, s.SetJobVersion(ctx, job, "2026.12.01"))
	must(t, s.ReturnJob(ctx, job))
	if got := wantState(t, s, job.ID, model.JobQueued); got.Attempt != 0 || got.ProfileID != profiles[1].ID || got.YtdlpVersion != "2026.12.01" {
		t.Errorf("returned job = %+v", got)
	}
	wantErr(t, s.ReturnJob(ctx, job), ErrLeaseLost)

	claim(t, s)
	if count, err := s.TakeOverJobs(ctx); count != 1 || err != nil {
		t.Errorf("took over %d jobs, %v", count, err)
	}
	if got := wantState(t, s, job.ID, model.JobQueued); got.Attempt != 1 {
		t.Errorf("a lost run is not counted: %+v", got)
	}
}

func TestHurryJobs(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	for _, class := range []model.ErrorClass{model.ErrExtractor, model.ErrNetwork} {
		enqueue(t, s, addItem(t, s, string(class), boxingDay).ID, string(class))
		must(t, s.FailJob(ctx, claim(t, s), Failure{Class: class, Text: "why", Detail: "raw", RunAfter: clock.read().Add(time.Hour)}))
	}
	items, err := s.HurryJobs(ctx, model.ErrExtractor)
	must(t, err)
	job := claim(t, s)
	if len(items) != 1 || items[0] != job.ItemID || job.ErrorDetail != "raw" || job.ErrorClass != model.ErrExtractor {
		t.Errorf("hurried %v, claimed %+v", items, job)
	}
	wantNoJob(t, s)
	if open, err := s.OpenJob(ctx, job.ItemID); err != nil || open.ID != job.ID {
		t.Errorf("open job = %+v, %v", open, err)
	}
}

// Two videos of one name: the first one's files were deleted by hand, and the second now has its path.
func TestCompletingOverAPathOfAnotherItem(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	complete := func(id string) Item {
		item := addItem(t, s, id, boxingDay)
		enqueue(t, s, item.ID, id+".com")
		must(t, s.CompleteJob(ctx, claim(t, s), 1, []File{
			{LibraryID: 1, Path: "clip.nfo", Kind: "nfo", Size: 1}, {LibraryID: 1, Path: "clip.mkv", Kind: "media", Size: 2}}))
		return item
	}
	first := complete("a")
	second := complete("b")
	for item, want := range map[int64]model.ItemState{first.ID: model.ItemMissing, second.ID: model.ItemHave} {
		got, err := s.GetItem(ctx, item)
		must(t, err)
		files, err := s.ListFiles(ctx, item)
		must(t, err)
		if got.State != want || len(files) != map[model.ItemState]int{model.ItemMissing: 0, model.ItemHave: 2}[want] {
			t.Errorf("item %d is %s with %d files, want %s", item, got.State, len(files), want)
		}
	}
}

func TestRecordingSlotDuringSitePause(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	a := addItem(t, s, "a", boxingDay)
	a.Media.Recording = &model.Recording{Site: "a.test", HasParts: true, Until: boxingDay.Add(time.Minute)}
	must(t, s.UpdateItemMedia(ctx, a.ID, a.Media))
	enqueue(t, s, a.ID, RecordingSite)
	next := func() (Job, error) { return s.ClaimJob(ctx, lease, "", Skip{RecordingsOnly: true}) }
	first, err := next()
	must(t, err)
	must(t, s.FailJob(ctx, first, Failure{Class: model.ErrRateLimited, RunAfter: boxingDay.Add(5 * time.Second)}))
	must(t, s.PauseSite(ctx, "a.test", boxingDay.Add(time.Hour)))
	b := enqueue(t, s, addItem(t, s, "b", boxingDay).ID, RecordingSite)
	clock.advance(30 * time.Second)
	_, err = next()
	wantErr(t, err, ErrNoJob)
	clock.advance(30 * time.Second)
	got, err := next()
	must(t, err)
	if got.ID != b.ID {
		t.Fatal(got)
	}
}
