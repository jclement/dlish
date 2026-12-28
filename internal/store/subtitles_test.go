package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var english = Subtitles{Langs: []string{"en"}}

const testSite = "youtube.com"

func sameSite(string) string { return testSite }

func TestAskSubtitles(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	wantErr(t, s.AskSubtitles(ctx, item.ID, english, testSite), ErrNotFound) // it is not on disk
	arrive(t, s, item.ID)
	must(t, s.AskSubtitles(ctx, item.ID, english, testSite))
	job := claim(t, s)
	if job.Kind != JobSubtitles || job.ItemID != item.ID || !slices.Equal(job.Subtitles.Langs, english.Langs) || job.Subtitles.Auto {
		t.Fatalf("job %+v", job)
	}
	// One that runs goes on as it is. One that stopped starts afresh, with the new wishes.
	must(t, s.AskSubtitles(ctx, item.ID, Subtitles{Langs: []string{"fr"}, Auto: true}, testSite))
	if job = wantState(t, s, job.ID, model.JobRunning); job.Subtitles.Auto {
		t.Error("a running job changed")
	}
	must(t, s.FailJob(ctx, job, Failure{Class: model.ErrUnknown, Text: "No."}))
	must(t, s.AskSubtitles(ctx, item.ID, Subtitles{Langs: []string{"fr"}, Auto: true}, testSite))
	if job = wantState(t, s, job.ID, model.JobQueued); !job.Subtitles.Auto || job.Subtitles.Langs[0] != "fr" || job.Attempt != 0 || job.ErrorText != "" {
		t.Errorf("job %+v", job)
	}
	// Asking for the video itself has nothing to move up.
	wantErr(t, s.MoveUp(ctx, item.ID), ErrNotFound)
}

func TestCompleteSubtitles(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	arrive(t, s, item.ID)
	read(t, s, item.ID, says(ChapterPassage, "one"))
	before, err := s.GetItem(ctx, item.ID)
	must(t, err)
	must(t, s.AskSubtitles(ctx, item.ID, english, testSite))
	must(t, s.CompleteSubtitles(ctx, claim(t, s), nil))
	if none, err := s.HasNoSubtitles(ctx, item.ID); err != nil || !none {
		t.Errorf("none = %v, %v", none, err)
	}
	must(t, s.AskSubtitles(ctx, item.ID, Subtitles{Langs: []string{"en"}, Auto: true}, testSite))
	at := time.UnixMilli(1766750400000)
	// The second was there before, but dlish had no record of it.
	must(t, s.CompleteSubtitles(ctx, claim(t, s), []File{
		{LibraryID: 2, Path: "a.en.srt", Kind: "subtitle", Size: 5, ModifiedAt: at},
		{LibraryID: 2, Path: "a.fr.srt", Kind: "subtitle", Size: 6, ModifiedAt: at, Found: true},
	}))
	files, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	own := map[string]bool{}
	for _, file := range files {
		if file.Kind == "subtitle" {
			own[file.Path] = !file.Found && file.ModifiedAt.Equal(at) && file.Size == 5
		}
	}
	if len(own) != 2 || !own["a.en.srt"] || own["a.fr.srt"] {
		t.Errorf("files %+v", files)
	}
	after, err := s.GetItem(ctx, item.ID)
	must(t, err)
	if after.State != model.ItemHave || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("the video changed: %+v", after)
	}
	if found, _ := search(t, s, "one"); found.Unread != 1 {
		t.Errorf("%d to read again, want 1", found.Unread)
	}
	if none, err := s.HasNoSubtitles(ctx, item.ID); err != nil || none {
		t.Errorf("none = %v, %v", none, err)
	}
}

// Asking for all passes over what has some, what is not there, and what is known to have none, but only for the
// same wishes.
func TestAskAllSubtitles(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, tally := addShow(t, s, films, true, listed("a", "b", "c", "d"))
	arrive(t, s, tally.Added[:3]...) // d is still wanted
	change(t, s, "INSERT INTO file (item_id, library_id, rel_path, kind, size, modified_at) VALUES (?, 2, 'a.srt', 'subtitle', 1, 1)", tally.Added[0])
	other := addItem(t, s, "elsewhere", boxingDay)
	arrive(t, s, other.ID)
	change(t, s, "UPDATE job SET state = 'done'")

	ask := func(of Shelf, want Subtitles, queued, known int) {
		t.Helper()
		got, err := s.AskAllSubtitles(ctx, of, want, sameSite)
		must(t, err)
		if got != (AskedSubtitles{Queued: queued, Known: known}) {
			t.Errorf("asked %+v of %+v: %+v, want %d and %d", want, of, got, queued, known)
		}
	}
	ofShow := Shelf{ShowID: show.ID}
	ask(ofShow, english, 2, 0)
	ask(ofShow, english, 0, 0) // both wait
	for range 2 {
		must(t, s.CompleteSubtitles(ctx, claim(t, s), nil))
	}
	if none, err := s.HasNoSubtitles(ctx, tally.Added[1]); err != nil || !none {
		t.Errorf("none = %v, %v", none, err)
	}
	ask(ofShow, english, 0, 2)
	ask(ofShow, Subtitles{Langs: []string{"en"}, Auto: true}, 2, 0) // machine-made ones may exist
	for range 2 {
		must(t, s.CompleteSubtitles(ctx, claim(t, s), nil))
	}
	ask(ofShow, english, 0, 2) // whoever has no machine-made ones has no others
	ask(Shelf{LibraryID: 2}, english, 1, 2)
	ask(Shelf{LibraryID: 1}, english, 0, 0)
	must(t, s.AskSubtitles(ctx, tally.Added[1], english, testSite)) // a person can still ask for that one
	ask(ofShow, Subtitles{Langs: []string{"en", "fr"}}, 1, 0)
}

// After pasted downloads and new videos, before the back catalogue.
func TestSubtitlesOrder(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	var ids []int64
	for _, name := range []string{"back", "new", "pasted", "all", "one"} {
		ids = append(ids, addItem(t, s, name, boxingDay).ID)
	}
	for i, priority := range []int{PriorityBackfill, PriorityNew, PriorityPasted} {
		_, _, err := s.EnqueueJob(ctx, NewJob{ItemID: ids[i], Site: testSite, Priority: priority})
		must(t, err)
	}
	arrive(t, s, ids[3:]...)
	_, err := s.AskAllSubtitles(ctx, Shelf{LibraryID: 2}, english, sameSite)
	must(t, err)
	must(t, s.AskSubtitles(ctx, ids[4], english, testSite))
	next, err := s.NextJobs(ctx, 9, model.JobQueued)
	must(t, err)
	want := []int64{ids[2], ids[4], ids[1], ids[3], ids[0]}
	for i, job := range next {
		if job.ItemID != want[i] {
			t.Errorf("place %d is item %d, want %d", i, job.ItemID, want[i])
		}
	}
	for _, id := range want {
		job := claim(t, s)
		if job.ItemID != id {
			t.Errorf("claimed item %d, want %d", job.ItemID, id)
		}
		wantNoJob(t, s) // a site has one at a time, whatever its kind
		must(t, s.CancelJob(ctx, job.ID))
	}
}

func TestSubtitlesLeaveWithTheVideo(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	arrive(t, s, item.ID)
	must(t, s.AskSubtitles(ctx, item.ID, english, testSite))
	job, err := openJob(ctx, s.db, item.ID)
	must(t, err)
	must(t, s.MarkMissing(ctx, item.ID))
	wantState(t, s, job.ID, model.JobCancelled)

	// One that has begun to file must take that back first.
	change(t, s, "UPDATE item SET state = 'have'")
	must(t, s.AskSubtitles(ctx, item.ID, english, testSite))
	job = claim(t, s)
	must(t, s.FilingJournal(job).Save(ctx, []byte("{}")))
	must(t, s.ReturnJob(ctx, job))
	must(t, s.MarkMissing(ctx, item.ID))
	wantState(t, s, job.ID, model.JobQueued)
	job = claim(t, s)
	must(t, s.DropJob(ctx, job))
	wantState(t, s, job.ID, model.JobCancelled)
	if entry, err := s.FilingJournal(job).Load(ctx); err != nil || entry != nil {
		t.Errorf("journal %q, %v", entry, err)
	}
}

// A limit deletes a video whose subtitles are only waited for, but not one whose subtitles are being fetched.
func TestLimitsAndSubtitles(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Last: 1, Unwatched: true})
	must(t, s.AskSubtitles(ctx, ids[3], english, testSite))
	running := claim(t, s)
	must(t, s.AskSubtitles(ctx, ids[4], english, testSite))
	gone := expire(t, s, show.ID, nil, true)
	slices.Sort(gone)
	if want := []int64{ids[1], ids[2], ids[4]}; !slices.Equal(gone, want) {
		t.Errorf("deleted %v, want %v", gone, want)
	}
	wantState(t, s, running.ID, model.JobRunning)
	wantNoJob(t, s)
}

func TestMigrationKeepsJobs(t *testing.T) {
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3},
		[2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql", "PRAGMA user_version = 5;"})
	job := wantState(t, s, 1, model.JobQueued)
	if job.Kind != JobDownload || len(job.Subtitles.Langs) != 0 {
		t.Errorf("job %+v", job)
	}
}

// What was read from subtitles before misses lines, so it is read again.
func TestMigrationReadsSubtitlesAgain(t *testing.T) {
	const withSubtitles = `INSERT INTO file (item_id, library_id, rel_path, kind, size) VALUES (4, 1, 'Films/four.en.srt', 'subtitle', 9);
		INSERT INTO passages_read VALUES (4, 0, NULL);`
	for name, test := range map[string]struct {
		extra string
		want  error
	}{"with subtitles": {withSubtitles, nil}, "without": {"", ErrNotFound}} {
		s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3},
			[2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql", test.extra + "INSERT OR IGNORE INTO passages_read SELECT id, 0, NULL FROM item; PRAGMA user_version = 5;"})
		if id, err := s.NextUnread(t.Context(), nil); !errors.Is(err, test.want) || err == nil && id != 4 {
			t.Errorf("%s: next to read is %d, %v", name, id, err)
		}
	}
}

// Once the site refused, every download that can run goes before the searches, until one of those is answered.
func TestSubtitlesGoLastAfterARefusal(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	var ids []int64
	for _, name := range []string{"back1", "back2", "sub1", "sub2", "sub3"} {
		ids = append(ids, addItem(t, s, name, boxingDay).ID)
	}
	for _, id := range ids[:2] {
		_, _, err := s.EnqueueJob(ctx, NewJob{ItemID: id, Site: testSite, Priority: PriorityBackfill})
		must(t, err)
	}
	arrive(t, s, ids[2:]...)
	_, err := s.AskAllSubtitles(ctx, Shelf{LibraryID: 2}, english, sameSite)
	must(t, err)
	next := func(want string) Job {
		t.Helper()
		job := claim(t, s)
		if job.Kind != want {
			t.Fatalf("claimed a %s job, want %s", job.Kind, want)
		}
		return job
	}
	refused := next(JobSubtitles)
	must(t, s.PauseSite(ctx, testSite, clock.read().Add(time.Hour)))
	must(t, s.FailJob(ctx, refused, Failure{Class: model.ErrRateLimited, RunAfter: clock.read().Add(2 * time.Hour)}))
	wantNoJob(t, s)
	clock.advance(time.Hour)
	must(t, s.CancelJob(ctx, next(JobDownload).ID))
	must(t, s.CancelJob(ctx, next(JobDownload).ID))
	must(t, s.CompleteSubtitles(ctx, next(JobSubtitles), nil))
	_, _, err = s.EnqueueJob(ctx, NewJob{ItemID: ids[0], Site: testSite, Priority: PriorityBackfill})
	must(t, err)
	last := next(JobSubtitles) // it was answered, so searches go before the back catalogue again

	// A refusal of the subtitles alone does not hold up downloads.
	must(t, s.PauseSubtitles(ctx, testSite, clock.read().Add(3*time.Hour)))
	must(t, s.FailJob(ctx, last, Failure{Class: model.ErrRateLimited, RunAfter: clock.read()}))
	must(t, s.CancelJob(ctx, next(JobDownload).ID))
	wantNoJob(t, s)
	if pauses, err := s.SubtitlePauses(ctx); err != nil || len(pauses) != 1 {
		t.Errorf("paused %v, %v", pauses, err)
	}
	must(t, s.RetryJob(ctx, last.ID)) // someone asked for it
	next(JobSubtitles)
}
