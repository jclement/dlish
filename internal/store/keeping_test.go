package store

import (
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// arrive files a show's items. The first was published and arrived today, the next a day before, and so on.
func arrive(t *testing.T, s *Store, ids ...int64) {
	t.Helper()
	for i, id := range ids {
		at := s.now().AddDate(0, 0, -i).UnixMilli()
		_, err := s.db.Exec("UPDATE item SET state = 'have', library_id = 2, published_at = ?, arrived_at = ?, created_at = ? WHERE id = ?", at, at, at, id)
		must(t, err)
		_, err = s.db.Exec("UPDATE job SET state = 'done' WHERE item_id = ?", id)
		must(t, err)
		_, err = s.db.Exec("INSERT INTO file (item_id, library_id, rel_path, kind, size, modified_at) VALUES (?, 2, 'f' || ?, 'media', 10, 1)", id, id)
		must(t, err)
	}
}

// keeping subscribes to a show with a limit and lets five videos arrive.
func keeping(t *testing.T, s *Store, keep Keep) (Show, []int64) {
	t.Helper()
	show, tally := addShow(t, s, films, true, listed("a", "b", "c", "d", "e"))
	arrive(t, s, tally.Added...)
	_, err := s.db.Exec("UPDATE show SET subscribed_at = ? WHERE id = ?", s.now().AddDate(0, 0, -100).UnixMilli(), show.ID)
	must(t, err)
	show.Keep = keep
	save(t, s, show)
	return show, tally.Added
}

// save changes a subscription to what show says.
func save(t *testing.T, s *Store, show Show) {
	t.Helper()
	must(t, s.ChangeSubscription(t.Context(), show.ID, func(now *Show) error { *now = show; return nil }))
}

// expire does what the queue does, without a look at the disk.
func expire(t *testing.T, s *Store, showID int64, away []int64, useDays bool) []int64 {
	t.Helper()
	show, err := s.GetShow(t.Context(), showID)
	must(t, err)
	spare, _, err := s.ListSpare(t.Context(), show, away)
	must(t, err)
	var among []int64
	for _, one := range spare {
		among = append(among, one.ItemID)
	}
	gone, err := s.Expire(t.Context(), showID, among, useDays)
	must(t, err)
	return gone
}

func change(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	_, err := s.db.Exec(query, args...)
	must(t, err)
}

// watch notes that someone watched a video some time ago, to its end or only a part.
func watch(t *testing.T, s *Store, id int64, ago time.Duration, finished bool) {
	t.Helper()
	position, at := 60_000, any(nil)
	if finished {
		position, at = 0, s.now().Add(-ago).UnixMilli()
	}
	_, err := s.db.Exec("INSERT INTO watch (item_id, position_ms, watched_at, updated_at) VALUES (?, ?, ?, ?)",
		id, position, at, s.now().Add(-ago).UnixMilli())
	must(t, err)
}

func TestExpire(t *testing.T) {
	for name, test := range map[string]struct {
		keep   Keep
		change func(t *testing.T, s *Store, show Show, ids []int64)
		away   []int64
		want   []int // positions of what goes; 0 is the newest
	}{
		"everything is kept":   {Keep{}, nil, nil, nil},
		"the last 3":           {Keep{Last: 3, Unwatched: true}, nil, nil, []int{3, 4}},
		"more than there are":  {Keep{Last: 9, Unwatched: true}, nil, nil, nil},
		"3 days":               {Keep{Days: 3, Unwatched: true}, nil, nil, []int{4}},
		"whichever is sooner":  {Keep{Last: 4, Days: 2, Unwatched: true}, nil, nil, []int{3, 4}},
		"its disk is away":     {Keep{Last: 1, Unwatched: true}, nil, []int64{2}, nil},
		"another disk is away": {Keep{Last: 4, Unwatched: true}, nil, []int64{1}, []int{4}},
		"asked for by a person": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			must(t, s.WantItem(t.Context(), ids[4], Route{LibraryID: 2}))
			_, err := s.db.Exec("UPDATE item SET state = 'have' WHERE id = ?", ids[4])
			must(t, err)
		}, nil, []int{3}},
		"in the list of another subscription": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			other := films
			other.ID = "PL1"
			addShow(t, s, other, true, listed("e"))
		}, nil, []int{3}},
		"only listed by another": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			other, entries := films, listed("e")
			other.ID, entries[0].Wanted = "PL1", false
			addShow(t, s, other, true, entries)
		}, nil, []int{3, 4}},
		"downloaded once as a list": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			addShow(t, s, films, false, listed("d"))
		}, nil, []int{4}},
		"filed by another show": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			_, err := s.db.Exec("UPDATE item SET show_id = NULL WHERE id = ?", ids[3])
			must(t, err)
		}, nil, []int{4}},
		"found on disk, not downloaded": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			_, err := s.db.Exec("UPDATE file SET found = 1 WHERE item_id = ?", ids[3])
			must(t, err)
		}, nil, []int{4}},
		"being downloaded again": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			_, err := s.db.Exec("UPDATE job SET state = 'queued' WHERE item_id = ?", ids[3])
			must(t, err)
		}, nil, []int{4}},
		"paused": {Keep{Last: 1, Unwatched: true}, func(t *testing.T, s *Store, show Show, _ []int64) {
			show.Paused = true
			save(t, s, show)
		}, nil, nil},
		"unsubscribed": {Keep{Last: 1, Unwatched: true}, func(t *testing.T, s *Store, show Show, _ []int64) {
			must(t, s.Unsubscribe(t.Context(), show.ID))
		}, nil, nil},
		"unwatched ones stay": {Keep{Last: 1}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			watch(t, s, ids[0], 48*time.Hour, true)
			watch(t, s, ids[2], 48*time.Hour, true)
			watch(t, s, ids[3], 48*time.Hour, false) // begun, not finished
		}, nil, []int{2}},
		"watched a moment ago": {Keep{Last: 2}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			watch(t, s, ids[3], time.Hour, true)
			watch(t, s, ids[4], 48*time.Hour, true)
		}, nil, []int{4}},
		"playing now, although unwatched ones may go": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			watch(t, s, ids[3], time.Minute, false)
		}, nil, []int{4}},
		"no dates, so the listing's order counts": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			change(t, s, "UPDATE item SET published_at = NULL")
		}, nil, []int{3, 4}},
		"all of one moment": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			change(t, s, "UPDATE item SET published_at = 7")
		}, nil, []int{3, 4}},
		"neither dates nor an order": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, _ []int64) {
			change(t, s, "UPDATE item SET published_at = NULL")
			change(t, s, "UPDATE show_entry SET place = NULL")
		}, nil, nil},
		"one without a date, in its place": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET published_at = NULL WHERE id = ?", ids[3])
		}, nil, []int{3, 4}},
		"one without a date, in a list that is not by date, may be older than all": {Keep{Last: 2, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET published_at = NULL WHERE id = ?", ids[4])
			change(t, s, "UPDATE show_entry SET place = 99 WHERE item_id = ?", ids[1])
		}, nil, nil},
		"a day without a time says nothing about that day": {Keep{Last: 1, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET published_at = published_at / 86400000 * 86400000 WHERE id = ?", ids[1])
			change(t, s, "UPDATE item SET published_at = (SELECT published_at FROM item WHERE id = ?) + 5 WHERE id = ?", ids[1], ids[0])
		}, nil, []int{2, 3, 4}},
		"nobody noted when its file was changed": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE file SET modified_at = NULL WHERE item_id = ?", ids[3])
		}, nil, []int{4}},
		"it arrived in 1970": {Keep{Days: 30, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET arrived_at = 5, published_at = NULL WHERE id = ?", ids[1])
		}, nil, nil},
		"it arrived before it was published": {Keep{Days: 30, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET arrived_at = ?, created_at = ? WHERE id = ?", s.now().AddDate(0, 0, -50).UnixMilli(), s.now().AddDate(0, 0, -50).UnixMilli(), ids[1])
		}, nil, nil},
		"it will arrive": {Keep{Days: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			change(t, s, "UPDATE item SET arrived_at = ? WHERE id = ?", s.now().AddDate(1, 0, 0).UnixMilli(), ids[4])
		}, nil, nil},
		"deleted ones leave room": {Keep{Last: 3, Unwatched: true}, func(t *testing.T, s *Store, _ Show, ids []int64) {
			must(t, s.DeleteItem(t.Context(), ids[0]))
		}, nil, []int{0, 4}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			show, ids := keeping(t, s, test.keep)
			if test.change != nil {
				test.change(t, s, show, ids)
			}
			expire(t, s, show.ID, test.away, true)
			var gone []int
			for i, id := range ids {
				item, err := s.GetItem(t.Context(), id)
				must(t, err)
				if item.State == model.ItemDeleted {
					gone = append(gone, i)
				}
			}
			if !slices.Equal(gone, test.want) {
				t.Errorf("deleted %v, want %v", gone, test.want)
			}
		})
	}
}

// Unsubscribing promises that the files stay, and subscribing again later does not take that back.
func TestExpireSparesAnEarlierSubscription(t *testing.T) {
	s, clock := openTest(t)
	show, _ := keeping(t, s, Keep{Last: 2, Unwatched: true})
	must(t, s.Unsubscribe(t.Context(), show.ID))
	clock.advance(time.Hour)
	again, tally := addShow(t, s, films, true, listed("a", "b", "c", "d", "e", "f"))
	if !again.Keep.IsZero() || len(tally.Added) != 1 {
		t.Errorf("subscribed again: %+v, %+v", again, tally)
	}
	again.Keep = Keep{Last: 1, Unwatched: true}
	save(t, s, again)
	if gone := expire(t, s, again.ID, nil, true); len(gone) != 0 {
		t.Errorf("deleted %v", gone)
	}
}

func TestListSpare(t *testing.T) {
	s, _ := openTest(t)
	show, ids := keeping(t, s, Keep{})
	show.Keep = Keep{Last: 2, Days: 300, Unwatched: true}
	want := Spare{ItemID: ids[2], PublishedAt: s.now().AddDate(0, 0, -2), Bytes: 10}
	if got, unclear, err := s.ListSpare(t.Context(), show, nil); err != nil || len(got) != 3 || !got[0].PublishedAt.Equal(want.PublishedAt) || got[0].Title == "" ||
		got[0].ItemID != want.ItemID || got[0].Bytes != want.Bytes || unclear != 0 {
		t.Errorf("%+v, %d unclear, %v", got, unclear, err)
	}
	if gone := expire(t, s, show.ID, nil, true); len(gone) != 0 {
		t.Errorf("counting saved the limit: %v", gone)
	}
	show.Keep = Keep{Days: 2, Unwatched: true}
	save(t, s, show)
	if gone := expire(t, s, show.ID, nil, false); len(gone) != 0 {
		t.Errorf("counted days although the clock may be wrong: %v", gone)
	}
	if gone, err := s.Expire(t.Context(), show.ID, ids[:1], true); err != nil || len(gone) != 0 {
		t.Errorf("deleted what it keeps: %v, %v", gone, err)
	}
}

// A change reads and writes in one go, so that two at the same time both last.
func TestChangeSubscriptionLosesNothing(t *testing.T) {
	s, _ := openTest(t)
	show, _ := keeping(t, s, Keep{})
	const changes = 20
	var all sync.WaitGroup
	for range changes {
		all.Go(func() {
			if err := s.ChangeSubscription(t.Context(), show.ID, func(now *Show) error { now.Keep.Last++; return nil }); err != nil {
				t.Error(err)
			}
		})
	}
	all.Wait()
	if got, err := s.GetShow(t.Context(), show.ID); err != nil || got.Keep.Last != changes {
		t.Errorf("%d of %d changes lasted, %v", got.Keep.Last, changes, err)
	}
}

func TestHasRoom(t *testing.T) {
	s, _ := openTest(t)
	show, ids := keeping(t, s, Keep{Last: 2, Unwatched: true})
	for i, want := range []bool{true, true, false} {
		item, err := s.GetItem(t.Context(), ids[i])
		must(t, err)
		item.Media.PublishedAt = s.now().AddDate(0, 0, -i)
		if got, err := s.HasRoom(t.Context(), show, item); err != nil || got != want {
			t.Errorf("number %d: %t, %v", i, got, err)
		}
	}
	// What a limit would not delete has room.
	oldest, err := s.GetItem(t.Context(), ids[4])
	must(t, err)
	for name, test := range map[string]struct {
		show func(*Show)
		item func(*Item)
		want bool
	}{
		"the oldest":                      {func(*Show) {}, func(*Item) {}, false},
		"unwatched ones stay":             {func(show *Show) { show.Keep.Unwatched = false }, func(*Item) {}, true},
		"paused":                          {func(show *Show) { show.Paused = true }, func(*Item) {}, true},
		"it came with another show":       {func(*Show) {}, func(item *Item) { item.ShowID = 0 }, true},
		"no date, but a place at the end": {func(*Show) {}, func(item *Item) { item.Media.PublishedAt = time.Time{} }, false},
	} {
		show, item := show, oldest
		item.Media.PublishedAt = s.now().AddDate(0, 0, -4)
		test.show(&show)
		test.item(&item)
		if got, err := s.HasRoom(t.Context(), show, item); err != nil || got != test.want {
			t.Errorf("%s: %t, %v", name, got, err)
		}
	}
	change(t, s, "UPDATE show_entry SET place = NULL WHERE item_id = ?", oldest.ID)
	oldest.Media.PublishedAt = time.Time{}
	if got, err := s.HasRoom(t.Context(), show, oldest); err != nil || !got {
		t.Errorf("no date and no place: %t, %v", got, err)
	}
}

// Where a listing puts new videos says how old they are, as far as that can be told.
func TestPlaces(t *testing.T) {
	keys := func(ids ...string) (keys []string) {
		for _, id := range ids {
			keys = append(keys, "youtube "+id)
		}
		return keys
	}
	for name, test := range map[string]struct {
		source model.Source
		lost   string // has no place before the check
		then   []string
		want   string // from the newest; those without a place are left out
	}{
		"new ones on top":       {model.SourcePlaylist, "", []string{"d", "c", "a", "b"}, "dcab"},
		"one further down":      {model.SourcePlaylist, "", []string{"d", "a", "c", "b"}, "dab"},
		"nothing new":           {model.SourcePlaylist, "", []string{"b", "a"}, "ab"},
		"the newest is missing": {model.SourcePlaylist, "", []string{"c", "b"}, "cb"},
		"the newest is missing, and the next has no place": {model.SourcePlaylist, "b", []string{"c", "b"}, "c"},
		"nothing familiar":             {model.SourcePlaylist, "", []string{"c", "d"}, "ab"},
		"order unclear":                {model.SourcePlaylist, "", nil, "ab"},
		"a playlist grows at the end":  {model.SourcePlaylist, "", []string{"a", "b", "c", "d"}, ""},
		"more of a channel than first": {model.SourceChannel, "", []string{"a", "b", "c", "d"}, "ab"},
	} {
		s, _ := openTest(t)
		listing := films
		listing.Source = test.source
		show, _ := addShow(t, s, listing, true, listed("a", "b"))
		change(t, s, "UPDATE show_entry SET place = NULL WHERE entry_key = ?", "youtube "+test.lost)
		_, err := s.RecordCheck(t.Context(), show.ID, Check{Entries: listed("c", "d"), Order: keys(test.then...)}, func(Show) Route { return Route{LibraryID: 2} })
		must(t, err)
		rows, err := s.db.Query("SELECT entry_key FROM show_entry WHERE place IS NOT NULL ORDER BY place DESC")
		got, err := collect(rows, err, func(row scanner) (key string, err error) { err = row.Scan(&key); return key, err })
		must(t, err)
		if joined := strings.ReplaceAll(strings.Join(got, ""), "youtube ", ""); joined != test.want {
			t.Errorf("%s: %s, want %s", name, joined, test.want)
		}
	}
}

// A members-only video may become public, so dlish looks again: ever more seldom, and a few at a time.
func TestLooksAgainAtMembersOnly(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	entries := listed("a", "b", "c", "short", "fine")
	for i, why := range []LeftOut{LeftOutMembers, LeftOutMembers, LeftOutMembers, LeftOutSkipped} {
		entries[i].Wanted, entries[i].LeftOut = false, why
	}
	entries[0].IsMembersOnly = true
	show, _ := addShow(t, s, films, true, entries)
	fine := claim(t, s)
	must(t, s.CompleteJob(ctx, fine, 2, nil))
	check := func(problem string) []int64 {
		t.Helper()
		tally, err := s.RecordCheck(ctx, show.ID, Check{Problem: problem}, func(Show) Route { return Route{LibraryID: 2} })
		must(t, err)
		return tally.Added
	}
	leftOut := func(members int) {
		t.Helper()
		totals, err := s.TotalsByShow(ctx)
		must(t, err)
		if got := totals[show.ID].LeftOut; got[LeftOutMembers] != members || got[LeftOutSkipped] != 1 {
			t.Errorf("left out: %+v", got)
		}
	}
	leftOut(3)
	if got := check(""); len(got) != 0 {
		t.Errorf("looked again at once: %v", got)
	}
	clock.advance(25 * time.Hour)
	if got := check("The site is down."); len(got) != 0 {
		t.Errorf("looked although the site is down: %v", got)
	}
	added := check("")
	if len(added) != looksAtOnce {
		t.Fatalf("looked at %v", added)
	}
	leftOut(1)
	item, err := s.GetItem(ctx, added[0])
	must(t, err)
	if item.Media.URL == "" || item.Media.IsMembersOnly || item.Asked {
		t.Errorf("item: %+v", item)
	}
	// Still for members only, so the wait doubles.
	for range added {
		job := claim(t, s)
		must(t, s.LeaveOut(ctx, job, Judged{Shows: 1, Why: map[int64]LeftOut{show.ID: LeftOutMembers}}))
	}
	leftOut(3)
	if got := check(""); len(got) != 1 {
		t.Errorf("the third: %v", got)
	}
	must(t, s.LeaveOut(ctx, claim(t, s), Judged{Shows: 1, Why: map[int64]LeftOut{show.ID: LeftOutMembers}}))
	clock.advance(25 * time.Hour)
	if got := check(""); len(got) != 0 {
		t.Errorf("looked again after a day: %v", got)
	}
	clock.advance(25 * time.Hour)
	if got := check(""); len(got) != looksAtOnce {
		t.Errorf("after two days: %v", got)
	}
	// Whoever subscribes afresh without skipping them is not told that they are left out.
	addShow(t, s, films, true, nil)
	if totals, err := s.TotalsByShow(ctx); err != nil || len(totals[show.ID].LeftOut) != 0 {
		t.Errorf("after subscribing again: %+v, %v", totals[show.ID], err)
	}
}

func TestTombstones(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	_, ids := keeping(t, s, Keep{})
	forget(t, s, ids[1]) // it is not deleted, so this does nothing
	must(t, s.DeleteItem(ctx, ids[0]))
	wantErr(t, s.DeleteItem(ctx, ids[0]), ErrNotFound)
	if buried, err := s.BuriedItems(ctx); err != nil || !slices.Equal(buried, ids[:1]) {
		t.Errorf("buried %v, %v", buried, err)
	}
	must(t, s.SetDefaultLibrary(ctx, 1))
	wantErr(t, s.DeleteLibrary(ctx, 2), ErrInUse)
	forget(t, s, ids[0])
	if buried, err := s.BuriedItems(ctx); err != nil || len(buried) != 0 {
		t.Errorf("buried %v, %v", buried, err)
	}
	if files, err := s.ListFiles(ctx, ids[1]); err != nil || len(files) != 1 {
		t.Errorf("files of another: %v, %v", files, err)
	}
	if found, err := s.ListTombstones(ctx); err != nil || len(found) != 1 || found[0] != (Tombstone{"youtube", "a", "Video a", model.ItemDeleted}) {
		t.Errorf("tombstones: %+v, %v", found, err)
	}
}

func TestSkipIsKept(t *testing.T) {
	s, _ := openTest(t)
	show, _ := addShow(t, s, films, true, nil)
	show.Skip = model.Skip{Shorts: true, Words: []string{"trailer"}, LongerThan: time.Hour}
	save(t, s, show)
	got, err := s.GetShow(t.Context(), show.ID)
	must(t, err)
	if !got.Skip.Shorts || !slices.Equal(got.Skip.Words, show.Skip.Words) || got.Skip.LongerThan != time.Hour {
		t.Errorf("skip: %+v", got.Skip)
	}
}

// A person's own file at a path stays theirs, and dlish's own stays dlish's, when a video comes back.
func TestFoundFiles(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	file := func(name string, size int64, found bool) File {
		return File{LibraryID: 1, Path: name, Kind: "media", Size: size, Found: found, ModifiedAt: boxingDay}
	}
	edited := file("d", 1, true)
	edited.ModifiedAt = boxingDay.Add(time.Minute)
	enqueue(t, s, item.ID, "youtube.com")
	must(t, s.CompleteJob(ctx, claim(t, s), 1, []File{file("a", 1, false), file("b", 1, false), file("c", 1, true), file("d", 1, false)}))
	must(t, s.MarkMissing(ctx, item.ID))
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 1}))
	enqueue(t, s, item.ID, "youtube.com")
	must(t, s.CompleteJob(ctx, claim(t, s), 1, []File{file("a", 1, true), file("b", 2, true), file("c", 1, true), edited}))
	files, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	if len(files) != 4 || files[0].Found || !files[1].Found || !files[2].Found || !files[3].Found || !files[0].ModifiedAt.Equal(boxingDay) {
		t.Errorf("files: %+v", files)
	}
}

// A deleted video is nowhere on the Watch page, and starts afresh if it is fetched again.
func TestDeletedIsNotWatched(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	const series = "youtube:channel:UCxxxx"
	first := addFiled(t, s, clock, "one", series, 1, time.Hour)
	second := addFiled(t, s, clock, "two", series, 2, time.Hour)
	_, err := s.SaveProgress(ctx, first, 20*time.Minute, time.Hour)
	must(t, err)
	must(t, s.DeleteItem(ctx, first))

	started, err := s.ListStarted(ctx, 10)
	must(t, err)
	newest, err := s.ListNewest(ctx, 10)
	must(t, err)
	if len(started) != 0 || !slices.Equal(ids(newest), []int64{second}) {
		t.Errorf("started %v, newest %v", ids(started), ids(newest))
	}
	show, err := s.GetFiledShow(ctx, 1, series)
	must(t, err)
	if len(show.Episodes) != 1 || show.NextID != second {
		t.Errorf("show: %+v", show)
	}
	_, err = s.GetPlayable(ctx, first)
	wantErr(t, err, ErrNotFound)
	// A page that is still playing it reports once more.
	_, err = s.SaveProgress(ctx, first, 30*time.Minute, time.Hour)
	wantErr(t, err, ErrNotFound)

	must(t, s.WantItem(ctx, first, Route{LibraryID: 1}))
	_, err = s.db.Exec("UPDATE item SET state = 'have' WHERE id = ?", first)
	must(t, err)
	if again, err := s.GetPlayable(ctx, first); err != nil || again.Card.Position != 0 || again.Card.Watched {
		t.Errorf("fetched again: %+v, %v", again.Card, err)
	}
	must(t, s.DeleteItem(ctx, first))
	must(t, s.DeleteItem(ctx, second))
	if cards, total, err := s.ListCards(ctx, CardQuery{}); err != nil || total != 0 {
		t.Errorf("cards: %+v, %v", cards, err)
	}
	_, err = s.GetFiledShow(ctx, 1, series)
	wantErr(t, err, ErrNotFound)
}

func TestImportContradiction(t *testing.T) {
	s, _ := openTest(t)
	show, ids := keeping(t, s, Keep{Last: 3, Unwatched: true})
	change(t, s, "UPDATE item SET published_at=NULL WHERE id IN (?,?)", ids[1], ids[2])
	change(t, s, "UPDATE item SET asked=1,published_at=? WHERE id=?", s.now().AddDate(0, 0, -50).UnixMilli(), ids[0])
	change(t, s, "UPDATE file SET found=1 WHERE item_id=?", ids[0])
	if gone := expire(t, s, show.ID, nil, true); len(gone) != 0 {
		t.Fatal("deleted despite conflicting dates", gone)
	}
}

// The released rule counted every video, including those protected for
// other reasons. A video spared by the limit may in turn spare others.
func releasedDeletions(videos []held, last int) map[int64]bool {
	ordered := isInOrder(videos)
	gone := map[int64]bool{}
	var kept []held
	for _, v := range videos {
		if !v.mayGo {
			continue
		}
		if v.isOld || last > 0 && countNewer(videos, v, ordered) >= last {
			gone[v.ItemID] = true
		} else {
			kept = append(kept, v)
		}
	}
	for len(kept) > 0 {
		for _, v := range videos {
			if gone[v.ItemID] && !v.isOld && !isNewer(kept[0], v, ordered) {
				delete(gone, v.ItemID)
				kept = append(kept, v)
			}
		}
		kept = kept[1:]
	}
	return gone
}

func TestImportReleasedLimits(t *testing.T) {
	s, _ := openTest(t)
	show, ids := keeping(t, s, Keep{Unwatched: true})
	r := rand.New(rand.NewPCG(19, 73))
	for trial := range 200 {
		show.Keep.Last = 1 + r.IntN(len(ids))
		show.Keep.Days = r.IntN(7)
		for _, id := range ids {
			var date any
			if r.IntN(3) != 0 {
				date = s.now().AddDate(0, 0, -r.IntN(8)).UnixMilli()
			}
			change(t, s, "UPDATE item SET published_at=?,asked=0 WHERE id=?", date, id)
			change(t, s, "UPDATE file SET found=? WHERE item_id=?", r.IntN(4) == 0, id)
		}
		// Found media alone already protects these rows. Clear asked above so
		// the reference always sees the full listing, even with the faulty filter.
		all, err := listHeld(t.Context(), s.db, show, s.now(), nil, deletingVideos)
		must(t, err)
		before := releasedDeletions(all, show.Keep.Last)
		change(t, s, "UPDATE item SET asked=1 WHERE id IN (SELECT item_id FROM file WHERE found=1)")
		spare, _, err := s.ListSpare(t.Context(), show, nil)
		must(t, err)
		for _, v := range spare {
			if !before[v.ItemID] {
				t.Fatalf("case %d newly deletes %d", trial, v.ItemID)
			}
		}
	}
}
