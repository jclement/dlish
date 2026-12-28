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

func agreeToAll(doom Doom) (Chosen, error) {
	chosen := Chosen{}
	for _, video := range doom.Videos {
		chosen[video.ItemID] = true
	}
	return chosen, nil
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
	if _, err := s.BeginDeletion(ctx, scope, func(Doom) (Chosen, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatal(err)
	}
	if now, err := s.GetShow(ctx, show.ID); err != nil || !now.Subscribed {
		t.Errorf("a refused deletion ended the subscription: %+v, %v", now, err)
	}

	ended, err := s.BeginDeletion(ctx, scope, func(Doom) (Chosen, error) { return Chosen{a: true, c: false}, nil })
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
	if waiting, err := s.WaitingDeletions(ctx); err != nil || !slices.Equal(waiting, []Waiting{{a, true}}) {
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

// doomed is a show whose videos a and b are filed, and are to be deleted with it.
func doomed(t *testing.T, s *Store) (show Show, a, b int64) {
	t.Helper()
	show, tally := addShow(t, s, films, true, listed("a", "b"))
	fileAsEpisodes(t, s, tally.Added...)
	_, err := s.BeginDeletion(t.Context(), Scope{Shows: []int64{show.ID}}, agreeToAll)
	must(t, err)
	return show, tally.Added[0], tally.Added[1]
}

func wantDoomed(t *testing.T, s *Store, want ...int64) {
	t.Helper()
	waiting, err := s.WaitingDeletions(t.Context())
	must(t, err)
	var got []int64
	for _, one := range waiting {
		got = append(got, one.ItemID)
	}
	if !slices.Equal(got, want) {
		t.Errorf("to be deleted: %v, want %v", got, want)
	}
}

// Whoever wants a video after the yes gets it, whichever way they say so.
func TestTheNewerWishWins(t *testing.T) {
	route := func(Show) Route { return Route{LibraryID: 2} }
	for name, wish := range map[string]func(*testing.T, *Store, int64){
		"a person asks for it": func(t *testing.T, s *Store, id int64) {
			if isKept, err := s.KeepItem(t.Context(), id); err != nil || !isKept {
				t.Errorf("kept: %v, %v", isKept, err)
			}
			if item, err := s.GetItem(t.Context(), id); err != nil || !item.Asked || item.State != model.ItemHave {
				t.Errorf("%+v, %v", item, err)
			}
		},
		"it is fetched again": func(t *testing.T, s *Store, id int64) {
			must(t, s.WantItem(t.Context(), id, Route{LibraryID: 2}))
		},
		"another list is added": func(t *testing.T, s *Store, _ int64) {
			if _, tally := addShow(t, s, list, true, listed("a")); tally.Have != 1 {
				t.Errorf("%+v", tally)
			}
		},
		"another list comes to have it": func(t *testing.T, s *Store, _ int64) {
			other, _ := addShow(t, s, list, true, listed("z"))
			if tally, err := s.RecordCheck(t.Context(), other.ID, Check{Entries: listed("a")}, route); err != nil || tally.Have != 1 {
				t.Errorf("%+v, %v", tally, err)
			}
			wantListed(t, s, 1)
		},
		"it was lost, and a show wants it back": func(t *testing.T, s *Store, id int64) {
			must(t, s.MarkMissing(t.Context(), id))
			entries := listed("a")
			entries[0].Again = true
			if _, tally := addShow(t, s, list, true, entries); len(tally.Added) != 1 {
				t.Errorf("%+v", tally)
			}
		},
		"it is found under another name": func(t *testing.T, s *Store, id int64) {
			_, _ = addShow(t, s, list, true, listed("alias"))
			must(t, s.MergeItem(t.Context(), claim(t, s), id))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			_, a, b := doomed(t, s)
			wish(t, s, a)
			wantDoomed(t, s, b)
			if isDeleted, err := s.DeleteAgreed(t.Context(), a); err != nil || isDeleted {
				t.Errorf("deleted all the same: %v, %v", isDeleted, err)
			}
		})
	}
}

func TestShowAddedAgainKeepsItsOwnFiles(t *testing.T) {
	s, _ := openTest(t)
	doomed(t, s)
	addShow(t, s, films, true, listed("a", "b"))
	wantDoomed(t, s)
	change(t, s, "UPDATE item SET state = 'deleted'; DELETE FROM file")
	if empty, err := s.EmptyShows(t.Context()); err != nil || len(empty) != 0 {
		t.Errorf("%+v, %v", empty, err)
	}
}

// The second safeguard, if something forgets the first: what came in after the yes is not what was agreed to.
func TestDeleteAgreedLeavesALaterArrival(t *testing.T) {
	s, _ := openTest(t)
	_, a, b := doomed(t, s)
	change(t, s, "UPDATE item SET arrived_at = arrived_at + 1 WHERE id = ?", a)
	for id, want := range map[int64]bool{a: false, b: true} {
		if isDeleted, err := s.DeleteAgreed(t.Context(), id); err != nil || isDeleted != want {
			t.Errorf("item %d: %v, %v", id, isDeleted, err)
		}
	}
	wantDoomed(t, s, b) // until its files are gone
}

// Nobody agreed to lose the files of a video that was shown without any.
func TestDeleteAgreedWithoutFiles(t *testing.T) {
	s, _ := openTest(t)
	_, tally := addShow(t, s, films, true, listed("a", "b"))
	a, b := tally.Added[0], tally.Added[1]
	arrive(t, s, a, b)
	must(t, s.MarkMissing(t.Context(), a))
	must(t, s.MarkMissing(t.Context(), b))
	must(t, s.WantItem(t.Context(), b, Route{LibraryID: 2}))
	enqueue(t, s, b, "youtube.com")
	_, err := s.BeginDeletion(t.Context(), Scope{Items: tally.Added}, func(Doom) (Chosen, error) { return Chosen{a: false, b: false}, nil })
	must(t, err)
	wantDoomed(t, s, a) // the other one only left the queue
	if isDeleted, err := s.DeleteAgreed(t.Context(), a); err != nil || !isDeleted {
		t.Errorf("%v, %v", isDeleted, err)
	}
	if buried, err := s.BuriedItems(t.Context()); err != nil || len(buried) != 0 {
		t.Errorf("files on record that a later round deletes: %v, %v", buried, err)
	}
}

// Another kind of job, as for subtitles, is about a video that is on disk.
func TestOtherJobsAreNotDownloads(t *testing.T) {
	s, _ := openTest(t)
	_, tally := addShow(t, s, films, true, listed("a"))
	a := tally.Added[0]
	arrive(t, s, a)
	change(t, s, "UPDATE job SET kind = 'subtitles', state = 'queued' WHERE item_id = ?", a)
	doom, err := s.FindDoom(t.Context(), Scope{Items: tally.Added})
	must(t, err)
	if len(doom.Videos) != 1 || doom.Videos[0].IsQueued || !doom.Videos[0].IsRecorded {
		t.Errorf("covers %+v", doom.Videos)
	}
	// Such a job ends with the yes. One that is there all the same is not lost without a word: see queue.buryAgreed.
	ended, err := s.BeginDeletion(t.Context(), Scope{Items: tally.Added}, agreeToAll)
	if err != nil || len(ended) != 1 || ended[0].Kind != JobSubtitles {
		t.Errorf("ended %+v, %v", ended, err)
	}
	wantState(t, s, ended[0].ID, model.JobCancelled)
	change(t, s, "UPDATE job SET state = 'needs_user' WHERE item_id = ?", a)
	_, err = s.DeleteAgreed(t.Context(), a)
	wantErr(t, err, ErrJobOpen)
	change(t, s, "UPDATE job SET state = 'done' WHERE item_id = ?", a)
	if isDeleted, err := s.DeleteAgreed(t.Context(), a); err != nil || !isDeleted {
		t.Errorf("%v, %v", isDeleted, err)
	}
}

func TestStopDeletion(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	show, a, b := doomed(t, s)
	must(t, s.StopDeletion(ctx)) // before the first
	if deletion, err := s.GetDeletion(ctx); err != nil || deletion != (Deletion{Total: 2, Stopped: 2}) {
		t.Errorf("%+v, %v", deletion, err)
	}
	must(t, s.ForgetDeletion(ctx))

	_, err := s.BeginDeletion(ctx, Scope{Items: []int64{a, b}, Shows: []int64{show.ID}}, agreeToAll)
	must(t, err)
	if ended, err := s.EndedShows(ctx); err != nil || len(ended) != 0 {
		t.Errorf("it had ended before: %q, %v", ended, err)
	}
	if _, err := s.DeleteAgreed(ctx, a); err != nil {
		t.Fatal(err)
	}
	if isDeleted, err := s.DeleteAgreed(ctx, a); err != nil || !isDeleted { // it is one already, and stays on the list
		t.Errorf("a second time: %v, %v", isDeleted, err)
	}
	must(t, s.StopDeletion(ctx)) // while the files of a go
	wantDoomed(t, s, a)
	if isDeleted, err := s.DeleteAgreed(ctx, b); err != nil || isDeleted { // by a round that had begun with it
		t.Errorf("deleted after Stop: %v, %v", isDeleted, err)
	}
	must(t, s.NoteDeletion(ctx, a, OutcomeGone))
	must(t, s.NoteDeletion(ctx, b, OutcomeGone)) // by a round that does not know yet
	if deletion, err := s.GetDeletion(ctx); err != nil || deletion != (Deletion{Total: 2, Stopped: 1}) {
		t.Errorf("%+v, %v", deletion, err)
	}
	// Its last video goes later by hand. Nobody agreed to lose the show's own files with that.
	change(t, s, "UPDATE item SET state = 'deleted'; DELETE FROM file")
	if empty, err := s.EmptyShows(ctx); err != nil || len(empty) != 0 {
		t.Errorf("%+v, %v", empty, err)
	}
}

func TestEndedShows(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	doomed(t, s)
	want := func(want ...string) {
		t.Helper()
		if got, err := s.EndedShows(ctx); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q, %v; want %q", got, err, want)
		}
	}
	want("Films")
	must(t, s.StopDeletion(ctx))
	want("Films")
	must(t, s.ForgetDeletion(ctx))
	want()
	// One with nothing on disk needs no report, and is not named in a later one.
	other, _ := addShow(t, s, list, true, listed("y"))
	_, err := s.BeginDeletion(ctx, Scope{Shows: []int64{other.ID}}, agreeToAll)
	must(t, err)
	want()
}

// While subtitles are put beside a video its turn waits, but that is no wish to keep it or its show.
func TestSubtitlesDoNotKeepAShow(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	show, tally := addShow(t, s, films, true, listed("a", "b"))
	fileAsEpisodes(t, s, tally.Added...)
	a, b := tally.Added[0], tally.Added[1]
	change(t, s, "UPDATE job SET state = 'done'")
	must(t, s.AskSubtitles(ctx, a, english, testSite))
	job := claim(t, s)
	must(t, s.FilingJournal(job).Save(ctx, []byte("{}")))
	ended, err := s.BeginDeletion(ctx, Scope{Shows: []int64{show.ID}}, agreeToAll)
	if err != nil || len(ended) != 0 {
		t.Fatalf("ended %+v, %v", ended, err)
	}
	wantDoomed(t, s, a, b)
	_, err = s.DeleteAgreed(ctx, a)
	wantErr(t, err, ErrJobOpen)
	if empty, err := s.EmptyShows(ctx); err != nil || len(empty) != 0 {
		t.Errorf("empty %+v, %v", empty, err)
	}
	must(t, s.CompleteSubtitles(ctx, job, []File{{LibraryID: 2, Path: "a.en.srt", Kind: "subtitle", Size: 5}}, MissingSubtitles{}))
	for _, id := range []int64{a, b} {
		if isDeleted, err := s.DeleteAgreed(ctx, id); err != nil || !isDeleted {
			t.Errorf("item %d: %v, %v", id, isDeleted, err)
		}
		must(t, s.ForgetFiles(ctx, id))
	}
	if empty, err := s.EmptyShows(ctx); err != nil || len(empty) != 1 {
		t.Errorf("empty %+v, %v; want the show", empty, err)
	}
}

func wantListed(t *testing.T, s *Store, want int) {
	t.Helper()
	if deletion, err := s.GetDeletion(t.Context()); err != nil || deletion.Listed != want {
		t.Errorf("%+v, %v; want %d that a subscription wants", deletion, err, want)
	}
}

// Only what stays without anybody having asked is news to whoever agreed to delete it.
func TestReportOfWhatASubscriptionKeeps(t *testing.T) {
	route := func(Show) Route { return Route{LibraryID: 2} }
	for name, test := range map[string]struct {
		wish func(*testing.T, *Store, int64)
		want int
	}{
		"a person adds the list": {func(t *testing.T, s *Store, _ int64) { addShow(t, s, list, true, listed("a")) }, 0},
		"a check finds it under another name": {func(t *testing.T, s *Store, id int64) {
			other, _ := addShow(t, s, list, true, nil)
			_, err := s.RecordCheck(t.Context(), other.ID, Check{Entries: listed("alias")}, route)
			must(t, err)
			must(t, s.MergeItem(t.Context(), claim(t, s), id))
		}, 1},
		"a person asks for it under another name": {func(t *testing.T, s *Store, id int64) {
			addShow(t, s, list, true, listed("alias"))
			change(t, s, "UPDATE item SET asked = 1 WHERE video_id = 'alias'")
			must(t, s.MergeItem(t.Context(), claim(t, s), id))
		}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			_, a, b := doomed(t, s)
			test.wish(t, s, a)
			wantDoomed(t, s, b)
			wantListed(t, s, test.want)
			_, err := s.DeleteAgreed(t.Context(), b)
			must(t, err)
			must(t, s.NoteDeletion(t.Context(), b, OutcomeGone))
			wantListed(t, s, test.want) // until someone has read it
			must(t, s.ForgetDeletion(t.Context()))
			wantListed(t, s, 0)
		})
	}
}

// What was only in the queue counts among what went.
func TestReportCountsTheQueue(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	show, tally := addShow(t, s, films, true, listed("a", "b", "c"))
	fileAsEpisodes(t, s, tally.Added[:2]...)
	_, err := s.BeginDeletion(ctx, Scope{Shows: []int64{show.ID}}, agreeToAll)
	must(t, err)
	want := func(want Deletion) {
		t.Helper()
		if deletion, err := s.GetDeletion(ctx); err != nil || deletion != want {
			t.Errorf("%+v, %v; want %+v", deletion, err, want)
		}
	}
	want(Deletion{Total: 3, Waiting: 2})
	must(t, s.StopDeletion(ctx))
	want(Deletion{Total: 3, Stopped: 2})
	must(t, s.ForgetDeletion(ctx))

	// With nothing on disk all is done at once, and there is nothing to report.
	other, _ := addShow(t, s, list, true, listed("y"))
	_, err = s.BeginDeletion(ctx, Scope{Shows: []int64{other.ID}}, agreeToAll)
	must(t, err)
	want(Deletion{})
}
