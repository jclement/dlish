package store

import (
	"slices"
	"testing"
	"time"
)

func shelve(t *testing.T, s *Store, on bool, ids ...int64) {
	t.Helper()
	_, err := s.Sort(t.Context(), SortChange{ItemIDs: ids, Archived: &on})
	must(t, err)
}

func TestArchiveReturn(t *testing.T) {
	for _, unwatched := range []bool{true, false} {
		for _, recent := range []bool{true, false} {
			s, c := openTest(t)
			show, ids := keeping(t, s, Keep{Last: 2, Unwatched: unwatched})
			old := ids[4]
			shelve(t, s, true, old)
			if recent {
				watch(t, s, old, time.Hour, true)
			}
			shelve(t, s, false, old)
			for i := range 2 {
				c.advance(25 * time.Hour)
				if gone := expire(t, s, show.ID, nil, true); slices.Contains(gone, old) {
					t.Fatalf("delete unwatched %t, recently watched %t, lost video on day %d", unwatched, recent, i+1)
				}
				must(t, s.SetWatched(t.Context(), []int64{old}, true))
			}
		}
	}
}

func TestArchiveBacklog(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Last: 2, Unwatched: true})
	change(t, s, "INSERT INTO show_folder VALUES(2,?,'Films','films')", kettle)
	change(t, s, "UPDATE item SET series_key=?", kettle)
	candidate, err := s.GetItem(ctx, ids[4])
	must(t, err)
	change(t, s, "UPDATE item SET state='wanted' WHERE id=?", candidate.ID)
	check := func(name string) {
		t.Helper()
		for _, newest := range []bool{false, true} {
			candidate.Media.PublishedAt = s.now().AddDate(-10, 0, 0)
			if newest {
				candidate.Media.PublishedAt = s.now().Add(time.Hour)
			}
			room, err := s.HasRoom(ctx, show, candidate)
			must(t, err)
			if room != newest {
				t.Errorf("%s: newest=%t, has room=%t", name, newest, room)
			}
		}
	}
	check("before")
	yes, no := true, false
	places := []ShowPlace{{2, kettle}}
	_, err = s.Sort(ctx, SortChange{Shows: places, Archived: &yes})
	must(t, err)
	check("archived show")
	_, err = s.Sort(ctx, SortChange{Shows: places, Archived: &no})
	must(t, err)
	shelve(t, s, true, ids[:4]...)
	check("archived videos")
}

func TestArchiveDeletedShow(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	b := addFiled(t, s, c, "b", kettle, 2, time.Minute)
	g, err := s.SaveGroup(ctx, 0, "Kitchen")
	must(t, err)
	yes := true
	_, err = s.Sort(ctx, SortChange{Shows: []ShowPlace{{1, kettle}}, Archived: &yes, GroupID: &g})
	must(t, err)
	must(t, s.DeleteItem(ctx, a))
	show, err := s.GetFiledShow(ctx, 1, kettle)
	must(t, err)
	if !show.Archived || show.GroupID != g {
		t.Fatal(show)
	}
	must(t, s.DeleteItem(ctx, b))
	fresh := addFiled(t, s, c, "c", kettle, 3, time.Minute)
	cards, _, err := s.ListCards(ctx, CardQuery{Ungrouped: true})
	must(t, err)
	recent, err := s.ListNewest(ctx, 9)
	must(t, err)
	if len(cards) != 1 || len(recent) != 1 || recent[0].ItemID != fresh {
		t.Fatal(cards, recent)
	}
}

func TestArchiveGroupCounts(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	a := addFiled(t, s, c, "a", kettle, 1, time.Minute)
	b := addFiled(t, s, c, "b", kettle, 2, time.Minute)
	g, err := s.SaveGroup(ctx, 0, "Kitchen")
	must(t, err)
	_, err = s.Sort(ctx, SortChange{Shows: []ShowPlace{{1, kettle}}, ItemIDs: []int64{a}, GroupID: &g})
	must(t, err)
	groups, err := s.Groups(ctx, 0)
	must(t, err)
	if groups.Groups[0].Unwatched != 2 || groups.Groups[0].Count != 2 {
		t.Error(groups)
	}
	shelve(t, s, true, a, b)
	recent, err := s.ListNewest(ctx, 9)
	must(t, err)
	show, err := s.GetFiledShow(ctx, 1, kettle)
	must(t, err)
	if len(recent) > 0 || show.NextID != 0 || len(show.Episodes) != 2 {
		t.Fatal(recent, show)
	}
	doom, err := s.FindDoom(ctx, Scope{Places: []ShowPlace{{1, kettle}}})
	must(t, err)
	for _, one := range doom.Videos {
		if !one.NeedsChoice() {
			t.Error("archived episode would go without a tick", one)
		}
	}
}

func TestArchiveDisplaced(t *testing.T) {
	s, _ := openTest(t)
	show, ids := keeping(t, s, Keep{Last: 2, Unwatched: true})
	shelve(t, s, true, ids[0])
	shelve(t, s, false, ids[0])
	// Only the third was displaced. The last two were over the limit already.
	if gone := expire(t, s, show.ID, nil, true); !slices.Equal(gone, ids[3:]) {
		t.Fatal(gone)
	}
}

// Fetching its subtitles keeps a video for that moment only.
func TestArchiveReturnDuringWork(t *testing.T) {
	s, c := openTest(t)
	show, ids := keeping(t, s, Keep{Last: 2, Unwatched: true})
	old := ids[4]
	shelve(t, s, true, old)
	change(t, s, `INSERT INTO job(item_id,kind,state,priority,site,attempt,run_after,error_class,error_text,error_detail,ytdlp_version,created_at,updated_at,lease_token,lease_until)
		VALUES(?,'subtitles','running',0,'x',0,1,'','','','',1,1,'t',1)`, old)
	shelve(t, s, false, old)
	change(t, s, "UPDATE job SET state='done',lease_token=NULL,lease_until=NULL WHERE kind='subtitles'")
	c.advance(25 * time.Hour)
	if gone := expire(t, s, show.ID, nil, true); slices.Contains(gone, old) {
		t.Fatal("lost a video that came back while its subtitles were fetched")
	}
}
