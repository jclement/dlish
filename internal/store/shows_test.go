package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var films = model.Listing{Extractor: "youtubetab", ID: "UCfilms", URL: "https://youtube.com/@films", Site: "youtube.com",
	Title: "Films", Channel: "Films", ChannelID: "UCfilms", Source: model.SourceChannel}

// listed returns wanted entries with the given IDs.
func listed(ids ...string) []Entry {
	entries := make([]Entry, len(ids))
	for i, id := range ids {
		entries[i] = Entry{Wanted: true, JobSite: "youtube.com", ListingEntry: model.ListingEntry{Extractor: "youtube", ID: id,
			Title: "Video " + id, URL: "https://youtube.com/watch?v=" + id}}
	}
	return entries
}

const longest = 7 * time.Hour // between two checks

// keysOf is the order of a listing whose newest comes first.
func keysOf(entries []Entry) []string {
	keys := make([]string, len(entries))
	for i, entry := range entries {
		keys[i] = entry.Key()
	}
	return keys
}

func addShow(t *testing.T, s *Store, listing model.Listing, subscribe bool, entries []Entry) (Show, Tally) {
	t.Helper()
	show, tally, err := s.AddShow(t.Context(), NewShow{Listing: listing, Entries: entries, Order: keysOf(entries), Route: Route{LibraryID: 2, Reason: "test"},
		Subscribe: subscribe, NextCheck: s.now().Add(time.Hour)})
	must(t, err)
	return show, tally
}

// step1 is what a server in use has after version 1: a filed episode, a deleted video, and a waiting
// download. Libraries, qualities and rules are left out where nothing here needs them.
const step1 = `
	INSERT INTO profile VALUES (1, 'Best', 0, 0, '[]', 0, 0, '[]');
	INSERT INTO library VALUES (1, 'Shows', '/media/shows', 'show', '', 1, '', 1), (2, 'Kids', '/media/kids', 'show', '', 1, '', 0);
	INSERT INTO item VALUES
		(1, 'youtube', 'one', 'One', 'Films', 1766750400000, 'none', '{"Extractor":"youtube","ID":"one","Title":"One"}', 'have', 1, NULL, 'x',
			'youtube:channel:UCfilms', 2025, 122601, 1, 2),
		(2, 'youtube', 'two', 'Two', 'Films', NULL, 'none', '{"Extractor":"youtube","ID":"two","Title":"Two"}', 'deleted', 1, NULL, 'x', NULL, NULL, NULL, 1, 2),
		(3, 'youtube', 'three', 'Three', 'Films', NULL, 'none', '{"Extractor":"youtube","ID":"three","Title":"Three"}', 'wanted', 1, NULL, 'x', NULL, NULL, NULL, 1, 2);
	INSERT INTO file VALUES (1, 1, 1, 'Films/one.mkv', 'media', 10, 1);
	INSERT INTO job VALUES (1, 3, 'download', 'queued', 0, 'youtube.com', 0, 0, NULL, NULL, NULL, '', '', '', '', 1, 1);
	PRAGMA user_version = 1;`

func TestMigrationKeepsStep1(t *testing.T) {
	ctx, path := t.Context(), filepath.Join(t.TempDir(), "dlish.db")
	schema, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	must(t, err)
	db, err := sql.Open("sqlite", path)
	must(t, err)
	_, err = db.Exec(string(schema) + step1)
	must(t, err)
	must(t, db.Close())

	s, err := Open(ctx, path, "/media")
	must(t, err)
	defer func() { must(t, s.Close()) }()
	libraries, err := s.ListLibraries(ctx)
	must(t, err)
	items, err := s.ListItems(ctx, ItemQuery{Limit: 10})
	must(t, err)
	files, err := s.ListFiles(ctx, 1)
	must(t, err)
	if len(libraries) != 2 || len(items) != 3 || len(files) != 1 {
		t.Fatalf("%d libraries, %d items, %d files", len(libraries), len(items), len(files))
	}
	for _, item := range items {
		if !item.Detailed || item.ShowID != 0 || !item.NotBefore.IsZero() {
			t.Errorf("item: %+v", item)
		}
	}
	// The old series keeps numbering by date, and a show made now knows the old videos.
	season, episode, err := s.PreviewEpisode(ctx, "youtube:channel:UCfilms", true, model.Media{Season: 1, Episode: 1}, boxingDay)
	if err != nil || season != 2026 || episode != 122601 {
		t.Errorf("next number: S%dE%d, %v", season, episode, err)
	}
	if _, tally := addShow(t, s, films, true, listed("one", "two", "three", "four")); tally.Have != 1 || tally.Removed != 1 ||
		tally.Queued != 1 || len(tally.Added) != 1 {
		t.Errorf("tally: %+v", tally)
	}
}

// step3 is a subscription with one video that someone began to watch, on top of step1.
const step3 = `
	INSERT INTO show (id, extractor, source_id, source, url, site, title, channel, channel_id, thumbnail,
		library_id, subscribed, paused, checked_at, listed_at, problem, created_at)
		VALUES (1, 'youtubetab', 'UCfilms', 'channel', 'https://www.youtube.com/channel/UCfilms', 'youtube.com', 'Films',
			'Films', 'UCfilms', '', 1, 1, 0, 5, 5, '', 5);
	INSERT INTO item (id, extractor, video_id, title, channel, published_at, live_status, media_json, state, library_id, rule_id, route_reason,
		series_key, season, episode, created_at, updated_at, show_id)
		VALUES (4, 'youtube', 'four', 'Four', 'Films', 9, 'none', '{"Extractor":"youtube","ID":"four"}', 'have', 1, NULL, 'x', NULL, NULL, NULL, 6, 7, 1);
	INSERT INTO show_entry (show_id, entry_key, item_id) VALUES (1, 'youtube four', 4), (1, 'youtube old', NULL);
	INSERT INTO file VALUES (2, 4, 1, 'Films/four.mkv', 'media', 10, 1);
	INSERT INTO job VALUES (2, 4, 'download', 'done', -1, 'youtube.com', 0, 0, NULL, NULL, NULL, '', '', '', '', 1, 1);
	INSERT INTO watch (item_id, position_ms, updated_at) VALUES (4, 60000, 8);
	PRAGMA user_version = 3;`

// step4 is what the search had read by then.
const step4 = `
	INSERT INTO passage (item_id, kind, starts, text) VALUES (4, 'subtitle', '[10000]', 'look at that dirigible');
	INSERT INTO passages_read VALUES (4, 0, NULL);
	PRAGMA user_version = 4;`

// openOld opens a database that a server made with older versions of dlish, each of which left something in it.
func openOld(t *testing.T, versions ...[2]string) *Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dlish.db")
	db, err := sql.Open("sqlite", path)
	must(t, err)
	for _, version := range versions {
		schema, err := migrationFiles.ReadFile("migrations/" + version[0])
		must(t, err)
		_, err = db.Exec(string(schema) + version[1])
		must(t, err)
	}
	must(t, db.Close())
	s, err := Open(t.Context(), path, "/media")
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	return s
}

func TestMigrationKeepsStep4(t *testing.T) {
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3}, [2]string{"0004_search.sql", step4})
	for words, want := range map[string][]int64{"four": {4}, "dirigible": {4}, "one": {1}, "two": nil} {
		if _, got := search(t, s, words); !slices.Equal(got, want) {
			t.Errorf("%q finds %v, want %v", words, got, want)
		}
	}
	if rows := indexed(t, s, 2); rows != 0 {
		t.Errorf("%d rows about a video that was deleted before", rows)
	}
	if found, _ := search(t, s, "four"); found.Unread != 1 { // only the first, which nobody had read yet
		t.Errorf("%d unread", found.Unread)
	}
	if started, err := s.ListStarted(t.Context(), 9); err != nil || !slices.Equal(ids(started), []int64{4}) {
		t.Errorf("began to watch %+v, %v", started, err)
	}
	must(t, s.DeleteItem(t.Context(), 4))
	if rows := indexed(t, s, 4); rows != 0 {
		t.Errorf("%d rows about a deleted video", rows)
	}
}

func TestMigrationKeepsStep3(t *testing.T) {
	ctx := t.Context()
	s := openOld(t, [2]string{"0001_init.sql", step1}, [2]string{"0002_shows.sql"}, [2]string{"0003_watching.sql", step3})
	for id, want := range map[int64]bool{1: true, 2: true, 3: true, 4: false} {
		if item, err := s.GetItem(ctx, id); err != nil || item.Asked != want {
			t.Errorf("item %d: asked %t, %v", id, item.Asked, err)
		}
	}
	show, err := s.GetShow(ctx, 1)
	must(t, err)
	if !show.Subscribed || !show.Skip.IsZero() || !show.Keep.IsZero() {
		t.Errorf("show: %+v", show)
	}
	if shows, err := s.ShowsWanting(ctx, 4); err != nil || len(shows) != 1 {
		t.Errorf("wanted by %+v, %v", shows, err)
	}
	if started, err := s.ListStarted(ctx, 9); err != nil || !slices.Equal(ids(started), []int64{4}) || started[0].Position != time.Minute {
		t.Errorf("began to watch %+v, %v", started, err)
	}
	// Nobody noted whether dlish wrote an old file. A person may delete it, but nothing does so by itself.
	show.Keep = Keep{Days: 1, Unwatched: true}
	must(t, s.SaveSubscription(ctx, show))
	if gone, err := s.Expire(ctx, 1, []int64{4}, true); err != nil || len(gone) != 0 {
		t.Errorf("deleted %v, %v", gone, err)
	}
	if files, err := s.ListFiles(ctx, 4); err != nil || len(files) != 1 || files[0].Found {
		t.Errorf("files: %+v, %v", files, err)
	}
}

func TestAddShow(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	addItem(t, s, "have", boxingDay)
	_, err := s.db.Exec("UPDATE item SET state = 'have'")
	must(t, err)
	gone := addItem(t, s, "gone", boxingDay)
	_, err = s.db.Exec("UPDATE item SET state = 'deleted' WHERE id = ?", gone.ID)
	must(t, err)

	entries := append(listed("new1", "have", "gone", "new2"), Entry{ListingEntry: listed("not wanted")[0].ListingEntry})
	show, tally := addShow(t, s, films, true, entries)
	if len(tally.Added) != 2 || tally.Have != 1 || tally.Removed != 1 || tally.Queued != 0 {
		t.Errorf("tally: %+v", tally)
	}
	item, err := s.GetItem(ctx, tally.Added[0])
	must(t, err)
	if item.Detailed || item.ShowID != show.ID || item.Media.ID != "new1" || item.Route.LibraryID != 2 || item.State != model.ItemWanted {
		t.Errorf("item: %+v", item)
	}
	// A link pasted afterwards is not kept waiting by the rest of the show.
	pasted := enqueue(t, s, addItem(t, s, "pasted", boxingDay).ID, "youtube.com")
	next, err := s.NextJobs(ctx, 10, model.JobQueued)
	must(t, err)
	if len(next) != 3 || next[0].ID != pasted.ID || next[1].ItemID != tally.Added[0] {
		t.Errorf("order: %+v", next)
	}

	// The same again changes nothing, and "download once" does not end a subscription.
	again, tally := addShow(t, s, films, false, entries)
	if again.ID != show.ID || !again.Subscribed || len(tally.Added) != 0 || tally.Queued != 2 {
		t.Errorf("again: %+v, %+v", again, tally)
	}
	seen, err := s.SeenEntries(ctx, show.ID)
	must(t, err)
	if len(seen) != 5 || !seen["youtube not wanted"] {
		t.Errorf("seen: %v", seen)
	}
}

func TestVideoInTwoShows(t *testing.T) {
	s, _ := openTest(t)
	first, tally := addShow(t, s, films, true, listed("a", "b"))
	other := films
	other.ID, other.Source = "PL1", model.SourcePlaylist
	second, tallyOther := addShow(t, s, other, true, listed("b", "c"))
	if len(tallyOther.Added) != 1 || tallyOther.Queued != 1 {
		t.Errorf("tally: %+v", tallyOther)
	}
	shared, err := s.GetItem(t.Context(), tally.Added[1])
	must(t, err)
	if shared.ShowID != first.ID {
		t.Error("the first show no longer files the video")
	}
	items, err := s.ListItems(t.Context(), ItemQuery{ShowID: second.ID, Limit: 10})
	must(t, err)
	totals, err := s.TotalsByShow(t.Context())
	must(t, err)
	if len(items) != 2 || totals[second.ID].Waiting != 2 || totals[first.ID].Waiting != 2 {
		t.Errorf("%d items, totals %+v", len(items), totals)
	}
}

// Of two shows' limits on one video, the one that lets more in counts, whichever show came first.
func TestDateLimitOfTwoShows(t *testing.T) {
	early, late := boxingDay.AddDate(-1, 0, 0), boxingDay
	for name, test := range map[string]struct{ first, second, want time.Time }{
		"later first":     {late, early, early},
		"earlier first":   {early, late, early},
		"unlimited first": {time.Time{}, late, time.Time{}},
		"unlimited last":  {late, time.Time{}, time.Time{}},
	} {
		s, _ := openTest(t)
		entries := listed("a")
		entries[0].NotBefore = test.first
		_, tally := addShow(t, s, films, true, entries)
		other := films
		other.ID = "PL1"
		entries[0].NotBefore = test.second
		addShow(t, s, other, true, entries)
		item, err := s.GetItem(t.Context(), tally.Added[0])
		must(t, err)
		if !item.NotBefore.Equal(test.want) {
			t.Errorf("%s: not before %s, want %s", name, item.NotBefore, test.want)
		}
	}
}

func TestMoveUp(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	entries := listed("a", "b")
	entries[1].NotBefore = boxingDay
	_, tally := addShow(t, s, films, true, entries)
	must(t, s.MoveUp(ctx, tally.Added[1]))
	wantErr(t, s.MoveUp(ctx, tally.Added[1]), ErrNotFound)
	job := claim(t, s)
	if job.ItemID != tally.Added[1] || job.Priority != PriorityPasted {
		t.Errorf("claimed %+v", job)
	}
	wantErr(t, s.LeaveOut(ctx, job, Judged{Shows: 1}), ErrWanted)
	wantState(t, s, job.ID, model.JobRunning)

	must(t, s.FailJob(ctx, job, Failure{Class: model.ErrUnknown}))
	stuck := claim(t, s)
	must(t, s.FailJob(ctx, stuck, Failure{Class: model.ErrMembersOnly}))
	shown, err := s.NextJobs(ctx, 9, model.JobNeedsUser)
	must(t, err)
	if len(shown) != 1 || shown[0].ID != job.ID {
		t.Errorf("a members-only video of a show asks for someone: %+v", shown)
	}
	must(t, s.MoveUp(ctx, tally.Added[0]))
	if again := claim(t, s); again.ID != stuck.ID || again.ErrorClass != "" {
		t.Errorf("claimed %+v", again)
	}
}

func TestLongShow(t *testing.T) {
	s, _ := openTest(t)
	ids := make([]string, 2000)
	for i := range ids {
		ids[i] = fmt.Sprintf("v%04d", i)
	}
	started := time.Now()
	show, tally := addShow(t, s, films, true, listed(ids...))
	if len(tally.Added) != len(ids) {
		t.Fatalf("added %d", len(tally.Added))
	}
	if _, tally = addShow(t, s, films, true, listed(ids...)); tally.Queued != len(ids) {
		t.Errorf("again: %+v", tally)
	}
	totals, err := s.TotalsByShow(t.Context())
	must(t, err)
	if totals[show.ID].Waiting != len(ids) {
		t.Errorf("totals: %+v", totals)
	}
	// Half a second here, but the race detector on a busy machine needs 24. This finds only what grows with
	// the square of the count.
	if took := time.Since(started); took > 90*time.Second {
		t.Errorf("took %s", took)
	}
}

func TestLeaveOut(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	known := addItem(t, s, "real", boxingDay)
	entries := listed("old", "alias", "fine")
	entries[0].NotBefore, entries[2].NotBefore = boxingDay, boxingDay
	show, tally := addShow(t, s, films, true, entries)
	judged := Judged{NotBefore: boxingDay, Shows: 1}
	for _, drop := range []func(Job) error{
		func(job Job) error { return s.LeaveOut(ctx, job, judged) },
		func(job Job) error { return s.MergeItem(ctx, job, known.ID) },
	} {
		job := claim(t, s)
		must(t, drop(job))
		_, err := s.GetItem(ctx, job.ItemID)
		wantErr(t, err, ErrNotFound)
		wantErr(t, drop(job), ErrLeaseLost)
	}
	seen, err := s.SeenEntries(ctx, show.ID)
	must(t, err)
	knownNow, err := s.KnownEntries(ctx, []model.ListingEntry{{Extractor: "youtube", ID: "old"}, {Extractor: "youtube", ID: "alias"}})
	must(t, err)
	if len(seen) != 3 || len(knownNow) != 1 || knownNow["youtube alias"].ItemID != known.ID {
		t.Errorf("seen %v, known %+v", seen, knownNow)
	}

	// Once its own page was read, an item is a video in its own right.
	fine, err := s.GetItem(ctx, tally.Added[2])
	must(t, err)
	fine.Media.ID = "fine, really"
	must(t, s.UpdateItemMedia(ctx, fine.ID, fine.Media))
	fine.Media.ID = "another"
	wantErr(t, s.UpdateItemMedia(ctx, fine.ID, fine.Media), ErrNotFound)
	job := claim(t, s)
	if err := s.MergeItem(ctx, job, known.ID); err == nil {
		t.Error("a video whose page was read became another one")
	}
	// While it was judged, another show came to want it, and then with no date limit.
	other := films
	other.ID, entries[2].NotBefore = "PL1", time.Time{}
	addShow(t, s, other, true, entries[2:])
	wantErr(t, s.LeaveOut(ctx, job, judged), ErrWanted)
	wantErr(t, s.LeaveOut(ctx, job, Judged{NotBefore: boxingDay, Shows: 2}), ErrWanted)
	must(t, s.LeaveOut(ctx, job, Judged{Shows: 2}))
}

func TestRecordCheck(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	show, _ := addShow(t, s, films, true, listed("a"))
	route := func(show Show) Route { return Route{LibraryID: show.LibraryID, Reason: "subscribed"} }
	due := func() int {
		t.Helper()
		shows, err := s.DueShows(ctx, longest)
		must(t, err)
		return len(shows)
	}
	if due() != 0 {
		t.Error("due at once")
	}
	clock.advance(2 * time.Hour)
	if due() != 1 {
		t.Error("not due after two hours")
	}
	clock.advance(-10 * 24 * time.Hour) // the clock was wrong when the show was added
	if due() != 1 {
		t.Error("a check planned by a wrong clock is waited for")
	}
	clock.advance(10 * 24 * time.Hour)
	later := clock.read().Add(time.Hour)
	found, err := s.RecordCheck(ctx, show.ID, Check{Problem: "The site is down.", Entries: listed("in the feed"), Next: later}, route)
	must(t, err)
	if len(found.Added) != 1 {
		t.Errorf("what was found before the failure is lost: %+v", found)
	}
	got, err := s.GetShow(ctx, show.ID)
	must(t, err)
	if got.Problem == "" || !got.CheckedAt.Equal(show.CheckedAt) || due() != 0 {
		t.Errorf("after a failure: %+v", got)
	}

	// Moved to another library while the site was answering.
	got.LibraryID = 3
	must(t, s.SaveSubscription(ctx, got))
	tally, err := s.RecordCheck(ctx, show.ID, Check{Entries: listed("b"), Next: later}, route)
	must(t, err)
	item, err := s.GetItem(ctx, tally.Added[0])
	must(t, err)
	if got, err = s.GetShow(ctx, show.ID); err != nil || item.Route.LibraryID != 3 || got.Problem != "" || !got.CheckedAt.Equal(clock.read()) {
		t.Errorf("after a success: %+v, item in %d, %v", got, item.Route.LibraryID, err)
	}

	wantErr(t, s.DeleteLibrary(ctx, 3), ErrInUse)
	got.Paused = true
	must(t, s.SaveSubscription(ctx, got))
	for _, end := range []func() error{func() error { return nil }, func() error { return s.Unsubscribe(ctx, show.ID) }} {
		must(t, end())
		if tally, err = s.RecordCheck(ctx, show.ID, Check{Entries: listed("c"), Next: later}, route); err != nil || len(tally.Added) != 0 {
			t.Errorf("recorded for nobody: %+v, %v", tally, err)
		}
	}
	if _, err := s.GetItem(ctx, item.ID); err != nil {
		t.Errorf("unsubscribing lost a video: %v", err)
	}
	wantErr(t, s.Unsubscribe(ctx, show.ID), ErrNotFound)
}

func TestSiteNumbers(t *testing.T) {
	s, _ := openTest(t)
	add := func(id string, season, episode int) int64 {
		t.Helper()
		item, _, err := s.AddItem(t.Context(), model.Media{Extractor: "x", ID: id, Title: id, Season: season, Episode: episode,
			PublishedAt: boxingDay}, Route{LibraryID: 1})
		must(t, err)
		return item.ID
	}
	special := func(id string, episode int) int64 {
		t.Helper()
		item, _, err := s.AddItem(t.Context(), model.Media{Extractor: "x", ID: id, Title: id, IsSpecial: true, Episode: episode,
			PublishedAt: boxingDay}, Route{LibraryID: 1})
		must(t, err)
		return item.ID
	}
	numbers := func(key string, ids ...int64) (got []string) {
		t.Helper()
		items, err := s.AllocateEpisodes(t.Context(), key, true, ids)
		must(t, err)
		for _, item := range items {
			got = append(got, fmt.Sprintf("S%dE%d", item.Season, item.Episode))
		}
		return got
	}
	// Taken, missing and partly missing numbers continue a season. They never become dates. Season 0 is
	// specials, which take no episode's number, and an episode number without a season means nothing.
	got := numbers("series", add("a", 1, 4), add("b", 1, 4), add("c", 2, 1), add("d", 0, 0), add("e", 1, 0), add("f", 1, 2),
		special("s1", 3), special("s2", 3), add("i", 0, 9), special("s3", 0))
	if want := []string{"S1E4", "S1E5", "S2E1", "S2E2", "S1E6", "S1E2", "S0E3", "S0E4", "S2E3", "S0E5"}; !slices.Equal(got, want) {
		t.Errorf("by the site: %v, want %v", got, want)
	}
	// One that begins with specials is numbered by the site too, and its episodes start in season 1.
	got = numbers("specials", special("s4", 1), add("j", 0, 0), add("k", 1, 2))
	if want := []string{"S0E1", "S1E1", "S1E2"}; !slices.Equal(got, want) {
		t.Errorf("specials first: %v, want %v", got, want)
	}
	// A series that began with dates stays with them.
	got = numbers("dated", add("g", 0, 0), add("h", 1, 1))
	if want := []string{"S2026E122601", "S2026E122602"}; !slices.Equal(got, want) {
		t.Errorf("by date: %v, want %v", got, want)
	}
}
