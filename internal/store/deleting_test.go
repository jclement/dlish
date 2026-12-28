package store

import (
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/jclement/dlish/internal/model"
)

var list = model.Listing{Source: model.SourcePlaylist, Extractor: "youtube", ID: "PL1", URL: "https://youtube.com/playlist?list=PL1", Site: "youtube.com", Title: "List"}

const filmsKey = "youtube:channel:UCfilms"

// file notes that items are filed as episodes of the test channel.
func fileAsEpisodes(t *testing.T, s *Store, ids ...int64) {
	t.Helper()
	arrive(t, s, ids...)
	for i, id := range ids {
		change(t, s, "UPDATE item SET series_key = ?, season = 2026, episode = ? WHERE id = ?", filmsKey, i+1, id)
	}
	if _, err := s.ClaimShowFolder(t.Context(), 2, filmsKey, []string{"Films"}); err != nil {
		t.Fatal(err)
	}
}

// covered describes what a scope covers: video IDs of the site, with "?" if a person has to choose.
func covered(t *testing.T, s *Store, scope Scope) (got []string) {
	t.Helper()
	doom, err := s.FindDoom(t.Context(), scope)
	must(t, err)
	for _, video := range doom.Videos {
		name := video.Title[len("Video "):]
		if video.NeedsChoice() != (len(video.WantedBy) > 0 || video.IsAsked) {
			t.Errorf("%s: needs a choice: %v", video.Title, video.NeedsChoice())
		}
		if len(video.WantedBy) > 0 {
			name += "?" + video.WantedBy[0]
		}
		if video.IsAsked {
			name += "?asked"
		}
		got = append(got, name)
	}
	slices.Sort(got)
	return got
}

func agreeToAll(doom Doom) (ids []int64, err error) {
	for _, video := range doom.Videos {
		ids = append(ids, video.ItemID)
	}
	return ids, nil
}

func TestFindDoom(t *testing.T) {
	s, _ := openTest(t)
	show, tally := addShow(t, s, films, true, listed("a", "b", "c", "d"))
	fileAsEpisodes(t, s, tally.Added[:3]...) // d still waits
	other, _ := addShow(t, s, list, true, listed("b", "z"))
	pasted := addItem(t, s, "pasted", s.now())
	arrive(t, s, pasted.ID)
	change(t, s, "UPDATE item SET title = 'Video p', asked = 1, series_key = ?, season = 2026, episode = 9 WHERE id = ?", filmsKey, pasted.ID)
	change(t, s, "UPDATE item SET asked = 1 WHERE id = ?", tally.Added[2]) // c was moved up by hand
	place := ShowPlace{2, filmsKey}

	whole := []string{"a", "b?List", "c?asked", "d", "p?asked"}
	for name, test := range map[string]struct {
		scope Scope
		want  []string
	}{
		"a subscription":                   {Scope{Shows: []int64{show.ID}}, whole},
		"the same show by its place":       {Scope{Places: []ShowPlace{place}}, whole},
		"both shows that want it":          {Scope{Shows: []int64{show.ID, other.ID}}, []string{"a", "b", "c?asked", "d", "p?asked", "z"}},
		"the one that only lists it":       {Scope{Shows: []int64{other.ID}}, []string{"b?Films", "z"}},
		"picked videos":                    {Scope{Items: []int64{tally.Added[0], tally.Added[1], tally.Added[2], pasted.ID}}, []string{"a", "b?List", "c", "p"}},
		"nothing that is there any more":   {Scope{Items: []int64{999}, Shows: []int64{999}, Places: []ShowPlace{{1, "gone"}}}, nil},
		"a show and one of its own videos": {Scope{Items: []int64{pasted.ID}, Shows: []int64{show.ID}}, []string{"a", "b?List", "c?asked", "d", "p"}},
	} {
		t.Run(name, func(t *testing.T) {
			if got := covered(t, s, test.scope); !slices.Equal(got, test.want) {
				t.Errorf("covers %q, want %q", got, test.want)
			}
		})
	}
	// Without a subscription or list, pasted videos are all there is of a show.
	change(t, s, "DELETE FROM file; DELETE FROM show_entry; DELETE FROM job; DELETE FROM item WHERE show_id IS NOT NULL")
	if got := covered(t, s, Scope{Places: []ShowPlace{place}}); !slices.Equal(got, []string{"p"}) {
		t.Errorf("a show of pasted videos covers %q", got)
	}
}

// All of a list that was downloaded once was asked for, and still it is that list.
func TestFindDoomOfAListDownloadedOnce(t *testing.T) {
	s, _ := openTest(t)
	_, tally := addShow(t, s, films, false, listed("a", "b"))
	fileAsEpisodes(t, s, tally.Added...)
	if got := covered(t, s, Scope{Places: []ShowPlace{{2, filmsKey}}}); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("covers %q", got)
	}
}

func TestBeginDeletion(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	show, tally := addShow(t, s, films, true, listed("a", "b", "c", "d"))
	fileAsEpisodes(t, s, tally.Added[:2]...)
	other, _ := addShow(t, s, list, true, listed("d"))
	scope := Scope{Shows: []int64{show.ID}}
	a, b, c, d := tally.Added[0], tally.Added[1], tally.Added[2], tally.Added[3]

	refused := errors.New("no")
	if _, err := s.BeginDeletion(ctx, scope, func(Doom) ([]int64, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if now, err := s.GetShow(ctx, show.ID); err != nil || !now.Subscribed {
		t.Errorf("a refused deletion ended the subscription: %+v, %v", now, err)
	}

	ended, err := s.BeginDeletion(ctx, scope, func(Doom) ([]int64, error) { return []int64{a, c}, nil })
	must(t, err)
	if len(ended) != 1 || ended[0].ItemID != c {
		t.Errorf("ended %+v", ended)
	}
	states := map[int64]model.ItemState{a: model.ItemHave, b: model.ItemHave, c: model.ItemDeleted, d: model.ItemWanted}
	for id, want := range states {
		if item, err := s.GetItem(ctx, id); err != nil || item.State != want {
			t.Errorf("item %d is %s, want %s; %v", id, item.State, want, err)
		}
	}
	if item, err := s.GetItem(ctx, d); err != nil || item.ShowID != other.ID {
		t.Errorf("what the other show wants would be filed with show %d, %v", item.ShowID, err)
	}
	if waiting, err := s.WaitingDeletions(ctx); err != nil || !slices.Equal(waiting, []int64{a}) {
		t.Errorf("waiting: %v, %v", waiting, err)
	}
	if now, err := s.GetShow(ctx, show.ID); err != nil || now.Subscribed {
		t.Errorf("still subscribed: %v", err)
	}
	// Neither a late check nor the other show fetches a deleted video.
	if tally, err := s.RecordCheck(ctx, show.ID, Check{Entries: listed("c", "new")}, func(Show) Route { return Route{LibraryID: 2} }); err != nil || len(tally.Added) != 0 {
		t.Errorf("a check after the end added %v, %v", tally.Added, err)
	}
	if _, tally := addShow(t, s, list, true, listed("c")); len(tally.Added) != 0 || tally.Removed != 1 {
		t.Errorf("another show fetched it again: %+v", tally)
	}
}

func TestBeginDeletionLeavesFilingAlone(t *testing.T) {
	s, _ := openTest(t)
	show, _ := addShow(t, s, films, true, listed("a", "b"))
	job := claim(t, s)
	must(t, s.FilingJournal(job).Save(t.Context(), []byte("{}")))
	doom, err := s.FindDoom(t.Context(), Scope{Shows: []int64{show.ID}})
	must(t, err)
	if len(doom.Videos) != 2 || !doom.Videos[0].IsFiling || doom.Videos[1].IsFiling {
		t.Errorf("covers %+v", doom.Videos)
	}
	_, err = s.BeginDeletion(t.Context(), Scope{Shows: []int64{show.ID}}, agreeToAll)
	wantErr(t, err, ErrFiling)
	// Some of its files may be in the library already, so one that stopped half way stays as well.
	_, err = s.db.ExecContext(t.Context(), "UPDATE job SET state = 'needs_user', lease_token = NULL, lease_until = NULL WHERE id = ?", job.ID)
	must(t, err)
	_, err = s.BeginDeletion(t.Context(), Scope{Shows: []int64{show.ID}}, agreeToAll)
	wantErr(t, err, ErrFiling)
	if now, err := s.GetShow(t.Context(), show.ID); err != nil || !now.Subscribed {
		t.Errorf("half of it was done: %+v, %v", now, err)
	}
}

func TestDeletionReport(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	_, tally := addShow(t, s, films, true, listed("a", "b"))
	arrive(t, s, tally.Added...)
	begin := func() {
		t.Helper()
		_, err := s.BeginDeletion(ctx, Scope{Items: tally.Added}, agreeToAll)
		must(t, err)
	}
	want := func(want Deletion) {
		t.Helper()
		if got, err := s.GetDeletion(ctx); err != nil || got != want {
			t.Errorf("%+v, %v; want %+v", got, err, want)
		}
	}
	begin()
	want(Deletion{Total: 2, Waiting: 2})
	must(t, s.NoteDeletion(ctx, tally.Added[0], OutcomeGone))
	want(Deletion{Total: 2, Waiting: 1})
	must(t, s.ForgetDeletion(ctx)) // too early
	want(Deletion{Total: 2, Waiting: 1})
	must(t, s.NoteDeletion(ctx, tally.Added[1], OutcomeGone))
	want(Deletion{}) // nothing to explain

	begin()
	must(t, s.NoteDeletion(ctx, tally.Added[0], OutcomeKept))
	must(t, s.NoteDeletion(ctx, tally.Added[1], OutcomeStuck))
	want(Deletion{Total: 2, Kept: 1, Stuck: 1})
	must(t, s.ForgetDeletion(ctx))
	want(Deletion{})
}

func TestEmptyShows(t *testing.T) {
	ctx := t.Context()
	place := ShowPlace{2, filmsKey}
	for name, test := range map[string]struct {
		change string // to the two videos that were agreed to
		empty  bool
		waits  bool // it is looked at again
	}{
		"all are gone":                         {"UPDATE item SET state = 'deleted'; DELETE FROM file; DELETE FROM deletion_item", true, true},
		"one waits":                            {"UPDATE item SET state = 'deleted' WHERE id = 1; DELETE FROM file WHERE item_id = 1", false, true},
		"files of one cannot be deleted":       {"UPDATE item SET state = 'deleted'; DELETE FROM file WHERE item_id = 1; DELETE FROM deletion_item", false, true},
		"one stays":                            {"UPDATE item SET state = 'deleted' WHERE id = 1; DELETE FROM file WHERE item_id = 1; DELETE FROM deletion_item", false, false},
		"one is missing, perhaps not for good": {"UPDATE item SET state = 'deleted' WHERE id = 1; UPDATE item SET state = 'missing' WHERE id = 2; DELETE FROM file WHERE item_id = 1; DELETE FROM deletion_item", false, false},
		"one is on its way again":              {"UPDATE item SET state = 'deleted'; DELETE FROM file; DELETE FROM deletion_item; UPDATE item SET state = 'wanted' WHERE id = 2; UPDATE job SET state = 'queued' WHERE item_id = 2", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			show, tally := addShow(t, s, films, true, listed("a", "b"))
			fileAsEpisodes(t, s, tally.Added...)
			must(t, s.inTx(ctx, func(tx *sql.Tx) error {
				return keepShowFiles(ctx, tx, tally.Added[0], []File{{LibraryID: 2, Path: "Films/tvshow.nfo", Kind: "nfo", Size: 5}})
			}))
			_, err := s.BeginDeletion(ctx, Scope{Shows: []int64{show.ID}}, agreeToAll)
			must(t, err)
			change(t, s, test.change)
			empty, err := s.EmptyShows(ctx)
			must(t, err)
			if len(empty) == 1 != test.empty {
				t.Errorf("empty: %+v", empty)
			}
			var waiting int
			must(t, s.db.QueryRow("SELECT COUNT(*) FROM deletion_show").Scan(&waiting))
			if waiting == 1 != test.waits {
				t.Errorf("%d shows wait", waiting)
			}
			if !test.empty {
				return
			}
			if files, err := s.ListShowFiles(ctx, place); err != nil || len(files) != 1 || empty[0].Folder != "Films" {
				t.Errorf("files %+v in %q, %v", files, empty[0].Folder, err)
			}
			must(t, s.ForgetShow(ctx, place))
			if files, err := s.ListShowFiles(ctx, place); err != nil || len(files) != 0 {
				t.Errorf("still on record: %+v, %v", files, err)
			}
			if folder, err := s.ShowFolder(ctx, place); err != nil || folder != "Films" {
				t.Errorf("the folder is not reserved any more: %q, %v", folder, err)
			}
		})
	}
}

// Whoever adds a show again gets its deleted videos only by asking for them.
func TestAddShowAgain(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	show, tally := addShow(t, s, films, true, listed("a", "b"))
	arrive(t, s, tally.Added...)
	_, err := s.BeginDeletion(ctx, Scope{Shows: []int64{show.ID}}, agreeToAll)
	must(t, err)
	for _, id := range tally.Added {
		must(t, s.DeleteItem(ctx, id))
		must(t, s.ForgetFiles(ctx, id))
		must(t, s.NoteDeletion(ctx, id, OutcomeGone))
	}
	show, second := addShow(t, s, films, true, listed("a", "b", "c"))
	if !show.Subscribed || len(second.Added) != 1 || second.Removed != 2 {
		t.Errorf("without asking: %+v", second)
	}
	entries := listed("a", "b")
	entries[0].Again = true
	_, third := addShow(t, s, films, true, entries)
	if !slices.Equal(third.Added, tally.Added[:1]) || third.Removed != 1 {
		t.Errorf("asking for one: %+v", third)
	}
	if item, err := s.GetItem(ctx, tally.Added[0]); err != nil || item.State != model.ItemWanted || !item.Asked || item.ShowID != show.ID {
		t.Errorf("%+v, %v", item, err)
	}
	if _, err := s.OpenJob(ctx, tally.Added[0]); err != nil {
		t.Errorf("it is not in the queue: %v", err)
	}
}
