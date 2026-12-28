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

func wantMissing(t *testing.T, s *Store, id int64, want MissingSubtitles) {
	t.Helper()
	if got, err := s.ListMissingSubtitles(t.Context(), id); err != nil || !slices.Equal(got.None, want.None) || !slices.Equal(got.Lost, want.Lost) {
		t.Errorf("missing %+v, %v; want %+v", got, err, want)
	}
}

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
	must(t, s.CompleteSubtitles(ctx, claim(t, s), nil, MissingSubtitles{}))
	wantMissing(t, s, item.ID, MissingSubtitles{None: []string{"en"}})
	must(t, s.AskSubtitles(ctx, item.ID, Subtitles{Langs: []string{"en"}, Auto: true}, testSite))
	at := time.UnixMilli(1766750400000)
	// The second was there before, but dlish had no record of it.
	must(t, s.CompleteSubtitles(ctx, claim(t, s), []File{
		{LibraryID: 2, Path: "a.en.srt", Kind: "subtitle", Size: 5, ModifiedAt: at},
		{LibraryID: 2, Path: "a.fr.srt", Kind: "subtitle", Size: 6, ModifiedAt: at, Found: true},
	}, MissingSubtitles{}))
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
	wantMissing(t, s, item.ID, MissingSubtitles{})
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
		must(t, s.CompleteSubtitles(ctx, claim(t, s), nil, MissingSubtitles{}))
	}
	wantMissing(t, s, tally.Added[1], MissingSubtitles{None: []string{"en"}})
	ask(ofShow, english, 0, 2)
	ask(ofShow, Subtitles{Langs: []string{"en"}, Auto: true}, 2, 0) // machine-made ones may exist
	for range 2 {
		must(t, s.CompleteSubtitles(ctx, claim(t, s), nil, MissingSubtitles{}))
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

// step6 is someone's yes to deleting a video whose turn had not come by then.
const step6 = `
	INSERT INTO deletion_item (item_id, with_files, arrived_at) SELECT id, 1, arrived_at FROM item WHERE id = 4;
	PRAGMA user_version = 6;`

func TestMigrationKeepsJobs(t *testing.T) {
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3},
		[2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql"}, [2]string{"0006_deleting.sql", step6})
	job := wantState(t, s, 1, model.JobQueued)
	if job.Kind != JobDownload || len(job.Subtitles.Langs) != 0 {
		t.Errorf("job %+v", job)
	}
	wantDoomed(t, s, 4)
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
			[2]string{"0004_search.sql", step4}, [2]string{"0005_keeping.sql"},
			[2]string{"0006_deleting.sql", test.extra + "INSERT OR IGNORE INTO passages_read SELECT id, 0, NULL FROM item;" + step6})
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
	must(t, s.CompleteSubtitles(ctx, next(JobSubtitles), nil, MissingSubtitles{}))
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

// What did not come with the others is asked for again, and only that. What the site has none of is not.
func TestLostSubtitlesAreAskedForAgain(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	arrive(t, s, item.ID)
	want := Subtitles{Langs: []string{"en", "fr", "de"}}
	ask := func(want Subtitles, queued int) {
		t.Helper()
		if asked, err := s.AskAllSubtitles(ctx, Shelf{LibraryID: 2}, want, sameSite); err != nil || asked != (AskedSubtitles{Queued: queued}) {
			t.Fatalf("asked %+v, %v; want %d", asked, err, queued)
		}
	}
	ask(want, 1)
	missing := MissingSubtitles{None: []string{"de"}, Lost: []string{"fr"}}
	must(t, s.CompleteSubtitles(ctx, claim(t, s), []File{{LibraryID: 2, Path: "a.en.srt", Kind: "subtitle", Size: 5}}, missing))
	wantMissing(t, s, item.ID, missing)
	ask(english, 0)
	ask(want, 1)
	again := claim(t, s)
	if !slices.Equal(again.Subtitles.Langs, []string{"fr"}) {
		t.Errorf("asked again for %q", again.Subtitles.Langs)
	}
	must(t, s.CompleteSubtitles(ctx, again, []File{{LibraryID: 2, Path: "a.fr.srt", Kind: "subtitle", Size: 5}}, MissingSubtitles{}))
	wantMissing(t, s, item.ID, MissingSubtitles{None: []string{"de"}})
	ask(want, 0)
}

// A search asked for by hand does not wait behind an old channel because the site refused something else.
func TestSearchByHandKeepsItsPlace(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	var ids []int64
	for _, name := range []string{"back", "many", "one"} {
		ids = append(ids, addItem(t, s, name, boxingDay).ID)
	}
	_, _, err := s.EnqueueJob(ctx, NewJob{ItemID: ids[0], Site: testSite, Priority: PriorityBackfill})
	must(t, err)
	arrive(t, s, ids[1:]...)
	must(t, s.AskSubtitles(ctx, ids[2], english, testSite))
	_, err = s.AskAllSubtitles(ctx, Shelf{LibraryID: 2}, english, sameSite)
	must(t, err)
	must(t, s.PauseSite(ctx, testSite, clock.read())) // over already
	want := func(id int64) Job {
		t.Helper()
		job := claim(t, s)
		if job.ItemID != id {
			t.Fatalf("claimed item %d, want %d", job.ItemID, id)
		}
		return job
	}
	// Once it was refused itself, a download gets a turn first, but still not the many.
	must(t, s.FailJob(ctx, want(ids[2]), Failure{Class: model.ErrRateLimited, RunAfter: clock.read(), KeepAttempts: true, IsRefusal: true}))
	must(t, s.CancelJob(ctx, want(ids[0]).ID))
	must(t, s.CancelJob(ctx, want(ids[2]).ID))
	want(ids[1])
}

// A refusal is about a video only if the site has served another since the last one.
func TestAnsweredOthers(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	refused := addItem(t, s, "refused", boxingDay)
	refuse := func(want bool) {
		t.Helper()
		job := claim(t, s)
		if got, err := s.AnsweredOthers(ctx, job); err != nil || got != want {
			t.Errorf("after %d refusals: %v, %v; want %v", job.Refusals, got, err, want)
		}
		clock.advance(time.Minute)
		must(t, s.FailJob(ctx, job, Failure{Class: model.ErrRateLimited, RunAfter: clock.read().Add(time.Hour), KeepAttempts: true, IsRefusal: true, IsOwn: want}))
	}
	serve := func(name, site string) {
		t.Helper()
		clock.advance(time.Minute)
		item := addItem(t, s, name, boxingDay)
		enqueue(t, s, item.ID, site)
		must(t, s.CompleteJob(ctx, claim(t, s), 2, nil))
	}
	serve("before", testSite)
	enqueue(t, s, refused.ID, testSite)
	refuse(false) // nothing to compare the first with
	clock.advance(time.Hour)
	refuse(false)
	serve("elsewhere", "other.test")
	clock.advance(time.Hour)
	refuse(false)
	// A search that is answered says nothing about downloads, but a download does about searches.
	change(t, s, "UPDATE job SET kind = 'subtitles', site = ? WHERE site = 'other.test'", testSite)
	change(t, s, "UPDATE job SET updated_at = ? WHERE kind = 'subtitles'", clock.read().Add(time.Minute).UnixMilli())
	clock.advance(time.Hour)
	refuse(false)
	serve("another", testSite)
	clock.advance(time.Hour)
	refuse(true)
	job, err := s.OpenJob(ctx, refused.ID)
	must(t, err)
	if job.Attempt != 0 || job.Refusals != 5 || job.OwnRefusals != 1 {
		t.Errorf("counted %+v", job)
	}
	must(t, s.RetryJob(ctx, job.ID))
	if job, err = s.OpenJob(ctx, refused.ID); err != nil || job.Refusals != 0 || job.OwnRefusals != 0 || job.refusedAt.Valid {
		t.Errorf("after trying again by hand: %+v, %v", job, err)
	}
}

// Once a site serves something again, priority counts as before, also for a job that was refused.
func TestServedSiteReturnsToTheUsualOrder(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	queue := func(name string, priority int) int64 {
		t.Helper()
		id := addItem(t, s, name, boxingDay).ID
		_, _, err := s.EnqueueJob(ctx, NewJob{ItemID: id, Site: testSite, Priority: priority})
		must(t, err)
		return id
	}
	pasted := queue("pasted", PriorityPasted)
	must(t, s.PauseSite(ctx, testSite, clock.read()))
	must(t, s.FailJob(ctx, claim(t, s), Failure{Class: model.ErrRateLimited, RunAfter: clock.read(), KeepAttempts: true, IsRefusal: true}))
	first, second := queue("first", PriorityBackfill), queue("second", PriorityBackfill)
	for _, want := range []int64{first, pasted, second} {
		job := claim(t, s)
		if job.ItemID != want {
			t.Errorf("claimed item %d, want %d", job.ItemID, want)
		}
		must(t, s.CompleteJob(ctx, job, 2, nil))
	}
}
