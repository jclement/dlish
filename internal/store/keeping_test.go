package store

import (
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// arrive gives a show's items a date, "days ago", and files them. IDs count up from the newest.
func arrive(t *testing.T, s *Store, ids ...int64) {
	t.Helper()
	for i, id := range ids {
		_, err := s.db.Exec("UPDATE item SET state = 'have', library_id = 2, published_at = ?, arrived_at = ? WHERE id = ?",
			s.now().AddDate(0, 0, -i).UnixMilli(), s.now().AddDate(0, 0, -i).UnixMilli(), id)
		must(t, err)
		_, err = s.db.Exec("UPDATE job SET state = 'done' WHERE item_id = ?", id)
		must(t, err)
		_, err = s.db.Exec("INSERT INTO file (item_id, library_id, rel_path, kind, size) VALUES (?, 2, 'f' || ?, 'media', 10)", id, id)
		must(t, err)
	}
}

// keeping subscribes to a show with a limit and lets five videos arrive.
func keeping(t *testing.T, s *Store, keep Keep) (Show, []int64) {
	t.Helper()
	show, tally := addShow(t, s, films, true, listed("a", "b", "c", "d", "e"))
	arrive(t, s, tally.Added...)
	show.Keep = keep
	must(t, s.SaveSubscription(t.Context(), show))
	return show, tally.Added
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
			must(t, s.SaveSubscription(t.Context(), show))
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
			_, err := s.Expire(t.Context(), show.ID, test.away, true)
			must(t, err)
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
	must(t, s.SaveSubscription(t.Context(), again))
	if gone, err := s.Expire(t.Context(), again.ID, nil, true); err != nil || len(gone) != 0 {
		t.Errorf("deleted %v, %v", gone, err)
	}
}

func TestCountExcess(t *testing.T) {
	s, _ := openTest(t)
	show, _ := keeping(t, s, Keep{})
	show.Keep = Keep{Last: 2, Days: 300, Unwatched: true}
	if got, err := s.CountExcess(t.Context(), show); err != nil || got != (Excess{Items: 3, Bytes: 30}) {
		t.Errorf("%+v, %v", got, err)
	}
	if gone, err := s.Expire(t.Context(), show.ID, nil, true); err != nil || len(gone) != 0 {
		t.Errorf("counting saved the limit: %v, %v", gone, err)
	}
	show.Keep = Keep{Days: 2, Unwatched: true}
	must(t, s.SaveSubscription(t.Context(), show))
	if gone, err := s.Expire(t.Context(), show.ID, nil, false); err != nil || len(gone) != 0 {
		t.Errorf("counted days although the clock may be wrong: %v, %v", gone, err)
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
}

func TestTombstones(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	_, ids := keeping(t, s, Keep{})
	must(t, s.ForgetFiles(ctx, ids[1])) // it is not deleted, so this does nothing
	must(t, s.DeleteItem(ctx, ids[0]))
	wantErr(t, s.DeleteItem(ctx, ids[0]), ErrNotFound)
	if buried, err := s.BuriedItems(ctx); err != nil || !slices.Equal(buried, ids[:1]) {
		t.Errorf("buried %v, %v", buried, err)
	}
	must(t, s.SetDefaultLibrary(ctx, 1))
	wantErr(t, s.DeleteLibrary(ctx, 2), ErrInUse)
	must(t, s.ForgetFiles(ctx, ids[0]))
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
	must(t, s.SaveSubscription(t.Context(), show))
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
		return File{LibraryID: 1, Path: name, Kind: "media", Size: size, Found: found}
	}
	enqueue(t, s, item.ID, "youtube.com")
	must(t, s.CompleteJob(ctx, claim(t, s), 1, []File{file("a", 1, false), file("b", 1, false), file("c", 1, true)}))
	must(t, s.MarkMissing(ctx, item.ID))
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 1}))
	enqueue(t, s, item.ID, "youtube.com")
	must(t, s.CompleteJob(ctx, claim(t, s), 1, []File{file("a", 1, true), file("b", 2, true), file("c", 1, true)}))
	files, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	if len(files) != 3 || files[0].Found || !files[1].Found || !files[2].Found {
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
