package store

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// replaced is a video with a new copy at new.mkv, and the file of an earlier one, f<id>, still on record.
func replaced(t *testing.T, s *Store) (show Show, id int64) {
	t.Helper()
	show, tally := addShow(t, s, films, true, listed("a"))
	id = tally.Added[0]
	arrive(t, s, id)
	must(t, s.DeleteItem(t.Context(), id))
	must(t, s.WantItem(t.Context(), id, Route{LibraryID: 2}))
	enqueue(t, s, id, "youtube.com")
	job, err := s.ClaimJob(t.Context(), time.Minute, "", Skip{})
	must(t, err)
	must(t, s.CompleteJob(t.Context(), job, 2, []File{{LibraryID: 2, Path: "new.mkv", Kind: "media", Size: 5, ModifiedAt: s.now()}}))
	return show, id
}

func paths(t *testing.T, list func() ([]File, error)) (got []string) {
	t.Helper()
	files, err := list()
	must(t, err)
	for _, file := range files {
		got = append(got, file.Path)
	}
	return got
}

func wantFiles(t *testing.T, s *Store, id int64, its, toRemove []string) {
	t.Helper()
	if got := paths(t, func() ([]File, error) { return s.ListFiles(t.Context(), id) }); !slices.Equal(got, its) {
		t.Errorf("its files: %q, want %q", got, its)
	}
	if got := paths(t, func() ([]File, error) { return s.FilesToRemove(t.Context(), id) }); !slices.Equal(got, toRemove) {
		t.Errorf("to be deleted: %q, want %q", got, toRemove)
	}
}

func TestEarlierCopyIsNotTheVideo(t *testing.T) {
	ctx := t.Context()
	s, _ := openTest(t)
	show, id := replaced(t, s)
	wantFiles(t, s, id, []string{"new.mkv"}, []string{"f1"})
	if buried, err := s.BuriedItems(ctx); err != nil || !slices.Equal(buried, []int64{id}) {
		t.Errorf("%v, %v", buried, err)
	}
	if totals, err := s.TotalsByShow(ctx); err != nil || totals[show.ID].Bytes != 5 {
		t.Errorf("%+v, %v", totals, err)
	}
	if totals, err := s.TotalsByLibrary(ctx); err != nil || totals[2] != (LibraryTotals{Items: 1, Bytes: 15}) {
		t.Errorf("%+v, %v", totals, err) // it does take space
	}
	doom, err := s.FindDoom(ctx, Scope{Items: []int64{id}})
	if err != nil || len(doom.Videos) != 1 || doom.Videos[0].Bytes != 5 {
		t.Errorf("%+v, %v", doom, err)
	}
	// Someone deletes the video while the old files go. Only what was looked at is forgotten.
	old, err := s.FilesToRemove(ctx, id)
	must(t, err)
	must(t, s.DeleteItem(ctx, id))
	must(t, s.ForgetFiles(ctx, id, old))
	wantFiles(t, s, id, []string{"new.mkv"}, []string{"new.mkv"})
}

// Its records go in other ways too. What is left of an earlier copy was agreed to go, and stays on record.
func TestEarlierCopyStaysOnRecord(t *testing.T) {
	for name, forget := range map[string]func(*testing.T, *Store, int64){
		"ignored": func(t *testing.T, s *Store, id int64) { must(t, s.IgnoreItem(t.Context(), id)) },
		"deleted without files": func(t *testing.T, s *Store, id int64) {
			must(t, s.MarkMissing(t.Context(), id))
			_, err := s.BeginDeletion(t.Context(), Scope{Items: []int64{id}}, func(Doom) (Chosen, error) { return Chosen{id: false}, nil })
			must(t, err)
			_, err = s.DeleteAgreed(t.Context(), id)
			must(t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			_, id := replaced(t, s)
			forget(t, s, id)
			if got := paths(t, func() ([]File, error) { return s.FilesToRemove(t.Context(), id) }); !slices.Equal(got, []string{"f1"}) {
				t.Errorf("to be deleted: %q", got)
			}
		})
	}
}

// Another video is filed where the earlier copy was. That file is no longer this one's, which has its new copy.
func TestEarlierCopyGivesUpItsPath(t *testing.T) {
	s, _ := openTest(t)
	_, id := replaced(t, s)
	_, tally := addShow(t, s, list, true, listed("z"))
	must(t, s.CompleteJob(t.Context(), claim(t, s), 2, []File{{LibraryID: 2, Path: "f1", Kind: "media", Size: 7, ModifiedAt: s.now()}}))
	wantFiles(t, s, id, []string{"new.mkv"}, nil)
	wantFiles(t, s, tally.Added[0], []string{"f1"}, nil)
	if item, err := s.GetItem(t.Context(), id); err != nil || item.State != model.ItemHave {
		t.Errorf("%s, %v", item.State, err)
	}
}

// A search for subtitles finds some of the earlier copy beside the new one. They are used, so they stay.
func TestSubtitlesOfAnEarlierCopy(t *testing.T) {
	s, _ := openTest(t)
	_, id := replaced(t, s)
	must(t, s.AskSubtitles(t.Context(), id, Subtitles{Langs: []string{"en"}}, "youtube.com"))
	found := File{LibraryID: 2, Path: "f1", Kind: "subtitle", Size: 10, Found: true, ModifiedAt: time.UnixMilli(1)}
	must(t, s.CompleteSubtitles(t.Context(), claim(t, s), []File{found}, MissingSubtitles{}))
	wantFiles(t, s, id, []string{"f1", "new.mkv"}, nil)
	files, err := s.ListFiles(t.Context(), id)
	if err != nil || files[0].Found || files[0].Kind != "subtitle" {
		t.Errorf("no longer dlish's own: %+v, %v", files, err)
	}
}

func TestMayBeSame(t *testing.T) {
	s, _ := openTest(t)
	_, id := replaced(t, s)
	_, tally := addShow(t, s, list, true, listed("w", "x", "y", "z"))
	arrive(t, s, tally.Added...) // of size 10, as the earlier copy
	change(t, s, "UPDATE file SET library_id = 1 WHERE item_id = ?", tally.Added[1])
	change(t, s, "UPDATE file SET size = 11 WHERE item_id = ?", tally.Added[2])
	must(t, s.DeleteItem(t.Context(), tally.Added[3])) // it goes as well
	old, err := s.FilesToRemove(t.Context(), id)
	must(t, err)
	files, err := s.MayBeSame(t.Context(), id, old[0])
	must(t, err)
	var got []string
	for _, file := range files {
		got = append(got, fmt.Sprint(file.LibraryID, " ", file.Path))
	}
	slices.Sort(got)
	if want := []string{"1 f3", "2 f2", "2 new.mkv"}; !slices.Equal(got, want) {
		t.Errorf("%q, want %q", got, want)
	}
}

// Only the files of a copy that was deleted go when a new one is there, however the video came to be wanted again.
func TestOnlyDeletedCopiesAreCleanedUp(t *testing.T) {
	for name, test := range map[string]struct {
		before string // SQL on its file
		leave  func(*Store, int64) error
		old    []string
	}{
		"deleted":                     {"found = 0", func(s *Store, id int64) error { return s.DeleteItem(t.Context(), id) }, []string{"f1"}},
		"deleted, nobody knows whose": {"found = 2", func(s *Store, id int64) error { return s.DeleteItem(t.Context(), id) }, []string{"f1"}},
		"deleted, not dlish's":        {"found = 1", func(s *Store, id int64) error { return s.DeleteItem(t.Context(), id) }, nil},
		"missing":                     {"found = 0", func(s *Store, id int64) error { return s.MarkMissing(t.Context(), id) }, nil},
		"missing, nobody knows whose": {"found = 2", func(s *Store, id int64) error { return s.MarkMissing(t.Context(), id) }, nil},
		"there":                       {"found = 0", func(*Store, int64) error { return nil }, nil},
		"deleted, found, then missing": {"found = 0", func(s *Store, id int64) error {
			return errors.Join(s.DeleteItem(t.Context(), id), s.WantItem(t.Context(), id, Route{LibraryID: 2}),
				exec(s, "UPDATE item SET state = 'missing' WHERE id = ?", id), s.MarkFound(t.Context(), id), s.MarkMissing(t.Context(), id))
		}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			_, tally := addShow(t, s, films, true, listed("a"))
			id := tally.Added[0]
			arrive(t, s, id)
			change(t, s, "UPDATE file SET "+test.before)
			must(t, test.leave(s, id))
			must(t, s.WantItem(t.Context(), id, Route{LibraryID: 2}))
			wantFiles(t, s, id, []string{"f1"}, nil) // not before the new copy is there
			enqueue(t, s, id, "youtube.com")
			must(t, s.CompleteJob(t.Context(), claim(t, s), 2, []File{{LibraryID: 2, Path: "new.mkv", Kind: "media", Size: 5, ModifiedAt: s.now()}}))
			wantFiles(t, s, id, []string{"new.mkv"}, test.old)
		})
	}
}

// A video can also be asked for again in the list of a show.
func TestDeletedCopyAskedForInAList(t *testing.T) {
	s, _ := openTest(t)
	_, tally := addShow(t, s, films, true, listed("a"))
	id := tally.Added[0]
	arrive(t, s, id)
	must(t, s.DeleteItem(t.Context(), id))
	entries := listed("a")
	entries[0].Again = true
	addShow(t, s, films, true, entries)
	wantFiles(t, s, id, []string{"f1"}, nil)
	must(t, s.CompleteJob(t.Context(), claim(t, s), 2, []File{{LibraryID: 2, Path: "new.mkv", Kind: "media", Size: 5, ModifiedAt: s.now()}}))
	wantFiles(t, s, id, []string{"new.mkv"}, []string{"f1"})
}

func exec(s *Store, query string, args ...any) error {
	_, err := s.db.Exec(query, args...)
	return err
}

// forget does what follows once the files of a video that are to be deleted are gone.
func forget(t *testing.T, s *Store, id int64) {
	t.Helper()
	files, err := s.FilesToRemove(t.Context(), id)
	must(t, err)
	must(t, s.ForgetFiles(t.Context(), id, files))
}
