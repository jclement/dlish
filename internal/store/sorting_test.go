package store

import (
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestSorting(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	b := addFiled(t, s, c, "b", "", 0, time.Minute)
	g, err := s.SaveGroup(ctx, 0, "Kitchen")
	must(t, err)
	_, err = s.SaveGroup(ctx, 0, "KITCHEN")
	wantErr(t, err, ErrDuplicate)
	other, err := s.SaveGroup(ctx, 0, "Books")
	must(t, err)
	must(t, s.OrderGroups(ctx, []int64{other, g}))
	yes := true
	place := []ShowPlace{{1, kettle}}
	_, err = s.Sort(ctx, SortChange{Shows: place, GroupID: &g})
	must(t, err)
	_, err = s.Sort(ctx, SortChange{ItemIDs: []int64{a}, GroupID: &other})
	must(t, err)
	later := addFiled(t, s, c, "c", kettle, 2, time.Minute)
	check := func(q CardQuery, want ...int64) {
		t.Helper()
		cards, _, err := s.ListCards(ctx, q)
		must(t, err)
		if !slices.Equal(ids(cards), want) {
			t.Fatalf("%+v: got %+v, want %v", q, cards, want)
		}
	}
	check(CardQuery{GroupID: other}, a)
	check(CardQuery{Ungrouped: true}, b)
	check(CardQuery{GroupID: g}, later)
	groups, err := s.Groups(ctx, 0)
	must(t, err)
	if groups.Groups[0].ID != other || groups.Groups[1].Unwatched != 2 || groups.Ungrouped.Count != 1 {
		t.Fatal(groups)
	}
	watch(t, s, a, time.Hour, true)
	watch(t, s, b, time.Hour, false)
	undo, err := s.Sort(ctx, SortChange{ItemIDs: []int64{a, b}, Watched: &yes, Archived: &yes, GroupID: &g})
	must(t, err)
	check(CardQuery{}, later)
	check(CardQuery{Archived: true, Watched: true}, b, a)
	next, err := s.GetPlayable(ctx, a)
	must(t, err)
	if !next.Card.Archived || next.Next == nil || next.Next.ItemID != later {
		t.Fatal(next)
	}
	_, err = s.Sort(ctx, SortChange{Restore: undo})
	must(t, err)
	check(CardQuery{GroupID: other}, a)
	again, err := s.Sort(ctx, SortChange{ItemIDs: []int64{a, b}, Watched: &yes, Archived: &yes, GroupID: &g})
	must(t, err)
	if !reflect.DeepEqual(undo, again) {
		t.Fatal("undo lost former marks")
	}
	must(t, s.DeleteGroup(ctx, other))
	_, err = s.Sort(ctx, SortChange{Restore: again})
	wantErr(t, err, ErrNotFound)
	check(CardQuery{Archived: true}, b, a)
	_, err = s.Sort(ctx, SortChange{Shows: place, Archived: &yes})
	must(t, err)
	newest := addFiled(t, s, c, "d", kettle, 3, time.Minute)
	check(CardQuery{})
	check(CardQuery{Archived: true}, newest, b)
	started, err := s.ListStarted(ctx, 10)
	must(t, err)
	recent, err := s.ListNewest(ctx, 10)
	must(t, err)
	show, err := s.GetFiledShow(ctx, 1, kettle)
	must(t, err)
	if len(started)+len(recent) != 0 || show.NextID != 0 || !show.Archived {
		t.Fatal(started, recent, show)
	}
}

func TestSortingLimits(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Last: 2, Unwatched: true})
	yes, no := true, false
	_, err := s.Sort(ctx, SortChange{ItemIDs: []int64{ids[0], ids[4]}, Archived: &yes})
	must(t, err)
	if got := expire(t, s, show.ID, nil, true); !slices.Equal(got, ids[3:4]) {
		t.Fatal(got)
	}
	_, err = s.Sort(ctx, SortChange{ItemIDs: []int64{ids[0], ids[4]}, Archived: &no})
	must(t, err)
	if got := expire(t, s, show.ID, nil, true); len(got) > 0 {
		t.Fatal(got)
	}
	change(t, s, "INSERT INTO show_folder VALUES(2,?,'Films','films')", kettle)
	change(t, s, "UPDATE item SET series_key=?, asked=0 WHERE state='have'", kettle)
	_, err = s.Sort(ctx, SortChange{Shows: []ShowPlace{{2, kettle}}, Archived: &yes})
	must(t, err)
	if got := expire(t, s, show.ID, nil, true); len(got) > 0 {
		t.Fatal(got)
	}
}

func TestSortingMove(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	b := addFiled(t, s, c, "b", kettle, 2, time.Minute)
	g, err := s.SaveGroup(ctx, 0, "Later")
	must(t, err)
	yes := true
	_, err = s.Sort(ctx, SortChange{Shows: []ShowPlace{{1, kettle}}, GroupID: &g, Archived: &yes})
	must(t, err)
	for i, id := range []int64{a, b} {
		must(t, s.BeginMove(ctx, []MoveWork{{ID: id, Plan: []byte("move"), Title: "Video"}}))
		work, err := s.NextMove(ctx)
		must(t, err)
		must(t, MoveJournal{s, work.Seq}.Save(ctx, []byte("moving")))
		before, err := s.ListFiles(ctx, id)
		must(t, err)
		after := slices.Clone(before)
		after[0].LibraryID = 2
		must(t, s.RecordMove(ctx, Replacement{Work: work, Before: before, After: after, Key: kettle, Folder: kettleFolder, OldFolder: kettleFolder, Season: 2026, Episode: i + 1, Route: Route{LibraryID: 2}}))
		must(t, s.FinishMove(ctx, work.Seq, "moved"))
		cards, _, err := s.ListCards(ctx, CardQuery{Archived: true})
		must(t, err)
		if len(cards) != 2-i {
			t.Fatal(cards)
		}
		for _, card := range cards {
			if card.GroupID != g {
				t.Fatal(card)
			}
		}
	}
}

func TestSortingDeletedVideo(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", "", 0, time.Minute)
	b := addFiled(t, s, c, "b", "", 0, time.Minute)
	yes := true
	undo, err := s.Sort(ctx, SortChange{ItemIDs: []int64{a, b}, Archived: &yes})
	must(t, err)
	must(t, s.DeleteItem(ctx, b))
	_, err = s.Sort(ctx, SortChange{Restore: undo})
	wantErr(t, err, ErrNotFound)
	cards, _, err := s.ListCards(ctx, CardQuery{Archived: true})
	must(t, err)
	if !slices.Equal(ids(cards), []int64{a}) {
		t.Fatal(cards)
	}
}

func TestSortingSearchAndNext(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	first := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	second := addFiled(t, s, c, "b", kettle, 2, time.Minute)
	third := addFiled(t, s, c, "c", kettle, 3, time.Minute)
	watch(t, s, second, time.Hour, false)
	read(t, s, second, says(SubtitlePassage, "lemon tart"))
	yes := true
	_, err := s.Sort(ctx, SortChange{ItemIDs: []int64{second}, Archived: &yes})
	must(t, err)
	p, err := s.GetPlayable(ctx, first)
	must(t, err)
	if p.Next == nil || p.Next.ItemID != third {
		t.Fatal(p.Next)
	}
	show, err := s.GetFiledShow(ctx, 1, kettle)
	must(t, err)
	if show.NextID != first {
		t.Fatal(show.NextID)
	}
	found, got := search(t, s, "lemon tart")
	if !slices.Equal(got, []int64{second}) || !found.Videos[0].Archived {
		t.Fatal(found)
	}
	_, err = s.Sort(ctx, SortChange{Shows: []ShowPlace{{1, kettle}}, Archived: &yes})
	must(t, err)
	found, _ = search(t, s, "copper kettle")
	if len(found.Shows) != 1 || !found.Shows[0].Archived {
		t.Fatal(found)
	}
}

func TestSortingAgeAndArrival(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Days: 1, Last: 1, Unwatched: true})
	change(t, s, "INSERT INTO show_folder VALUES(2,?,'Films','films')", kettle)
	change(t, s, "UPDATE item SET series_key=? WHERE id=?", kettle, ids[3])
	yes := true
	undo, err := s.Sort(ctx, SortChange{Shows: []ShowPlace{{2, kettle}}, Archived: &yes})
	must(t, err)
	old, err := s.GetItem(ctx, ids[4])
	must(t, err)
	old.Media.PublishedAt = s.now().AddDate(0, 0, -4)
	old.SeriesKey = kettle
	room, err := s.HasRoom(ctx, show, old)
	must(t, err)
	if !room {
		t.Fatal("skipped an arrival in an archived show")
	}
	if got := expire(t, s, show.ID, nil, true); slices.Contains(got, ids[3]) {
		t.Fatal(got)
	}
	_, err = s.Sort(ctx, SortChange{Restore: undo})
	must(t, err)
	if got := expire(t, s, show.ID, nil, true); len(got) > 0 {
		t.Fatal(got)
	}
}

func TestSortingShowMarksAndGroups(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	b := addFiled(t, s, c, "b", kettle, 2, time.Minute)
	g, err := s.SaveGroup(ctx, 0, "Study")
	must(t, err)
	watch(t, s, a, time.Hour, false)
	yes := true
	undo, err := s.Sort(ctx, SortChange{Shows: []ShowPlace{{1, kettle}}, ItemIDs: []int64{b}, GroupID: &g, Watched: &yes})
	must(t, err)
	if len(undo) != 3 {
		t.Fatal(undo)
	}
	cards, _, err := s.ListCards(ctx, CardQuery{Watched: true})
	must(t, err)
	if len(cards) != 1 || cards[0].GroupID != g || cards[0].Unwatched != 0 {
		t.Fatal(cards)
	}
	must(t, s.DeleteGroup(ctx, g))
	cards, _, err = s.ListCards(ctx, CardQuery{Watched: true, Ungrouped: true})
	must(t, err)
	if len(cards) != 1 || cards[0].GroupID != 0 {
		t.Fatal(cards)
	}
	_, err = s.Sort(ctx, SortChange{Restore: undo})
	must(t, err)
	started, err := s.ListStarted(ctx, 10)
	must(t, err)
	if len(started) != 1 || started[0].ItemID != a || started[0].Position != time.Minute {
		t.Fatal(started)
	}
}

func TestSortingChannels(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	for _, id := range []string{"a", "b", "c"} {
		item, err := s.GetItem(ctx, addFiled(t, s, c, id, "", 0, time.Minute))
		must(t, err)
		item.Media.ChannelID = "1"
		if id == "c" {
			item.Media.ChannelID = "2"
		}
		must(t, s.UpdateItemMedia(ctx, item.ID, item.Media))
	}
	cards, _, err := s.ListCards(ctx, CardQuery{Ungrouped: true})
	must(t, err)
	keys, err := s.SortChannels(ctx, cards)
	must(t, err)
	if len(keys) != 3 || keys[cards[0].ItemID] == keys[cards[1].ItemID] || keys[cards[1].ItemID] != keys[cards[2].ItemID] {
		t.Fatal(keys)
	}
}
