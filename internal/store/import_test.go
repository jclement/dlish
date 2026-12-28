package store

import (
	"errors"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func importFilm(t *testing.T, s *Store, id string) Import {
	t.Helper()
	lib, err := s.GetLibrary(t.Context(), 2)
	must(t, err)
	return Import{Library: lib, SeriesKey: "youtube:channel:UCfilms", Media: model.Media{Extractor: "youtube", Site: "youtube.com", ID: id, Title: id, Channel: "Films", ChannelID: "UCfilms", LiveStatus: model.LiveNone, Kind: model.KindVideo}, Files: []File{{Path: id + ".mp4", Kind: "media", Size: 10, ModifiedAt: s.now()}}}
}

func TestImportSubscription(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	must(t, s.ImportOne(ctx, importFilm(t, s, "film"), false))
	seen := importFilm(t, s, "seen")
	seen.Files = nil
	must(t, s.ImportOne(ctx, seen, false))
	item, err := s.FindItem(ctx, "youtube", "film")
	must(t, err)
	show, tally := addShow(t, s, films, true, listed("film", "seen"))
	if tally.Have != 1 || tally.Removed != 1 || len(tally.Added) != 0 || item.ShowID != show.ID {
		t.Fatal(item.ShowID, show.ID, tally)
	}
}

func TestImportLimitsAndOldCopies(t *testing.T) {
	for _, manage := range []bool{false, true} {
		s, c := openTest(t)
		ctx := t.Context()
		show, _ := addShow(t, s, films, true, nil)
		show.Keep = Keep{Days: 1, Unwatched: true}
		save(t, s, show)
		must(t, s.ImportOne(ctx, importFilm(t, s, "one"), manage))
		item, err := s.FindItem(ctx, "youtube", "one")
		must(t, err)
		c.advance(3 * 24 * time.Hour)
		gone := expire(t, s, show.ID, nil, true)
		if (len(gone) == 1) != manage {
			t.Fatal(manage, gone)
		}
		if !manage {
			must(t, s.DeleteItem(ctx, item.ID))
		}
		must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 2}))
		enqueue(t, s, item.ID, "youtube.com")
		job, err := s.ClaimJob(ctx, time.Minute, "", Skip{})
		must(t, err)
		must(t, s.CompleteJob(ctx, job, 2, []File{{LibraryID: 2, Path: "new.mp4", Size: 12, Kind: "media", ModifiedAt: s.now()}}))
		var old []string
		if manage {
			old = []string{"one.mp4"}
		}
		wantFiles(t, s, item.ID, []string{"new.mp4"}, old)
	}
}

func TestImportBusy(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	in := importFilm(t, s, "one")
	must(t, s.ImportOne(ctx, in, false))
	item, err := s.FindItem(ctx, "youtube", "one")
	must(t, err)
	must(t, s.MarkMissing(ctx, item.ID))
	in.Previous = item.ID
	change(t, s, "INSERT INTO refile(item_id,title,plan) VALUES(?, 'one', x'00')", item.ID)
	if !errors.Is(s.ImportOne(ctx, in, true), ErrInUse) {
		t.Fatal("imported during a move")
	}
	change(t, s, "DELETE FROM refile")
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 2}))
	enqueue(t, s, item.ID, "youtube.com")
	if !errors.Is(s.ImportOne(ctx, in, true), ErrInUse) {
		t.Fatal("imported during download")
	}
	files, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	if len(files) != 1 || !files[0].Found {
		t.Fatal(files)
	}
}
