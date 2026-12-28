package store

import (
	"database/sql"
	"errors"

	"strconv"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func importFilm(t *testing.T, s *Store, id string) Import {
	t.Helper()
	lib, err := s.GetLibrary(t.Context(), 2)
	must(t, err)
	return Import{Library: lib, SeriesKey: "youtube:channel:UCfilms", Media: model.Media{Extractor: "youtube", Site: "youtube.com", ID: id, Title: id, Channel: "Films", ChannelID: "UCfilms", LiveStatus: model.LiveNone, Kind: model.KindVideo}, Files: []File{{Path: id + ".mp4", Kind: "media", Size: 123, ModifiedAt: s.now()}}}
}

func TestImportSubscription(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	must(t, s.ImportOne(ctx, importFilm(t, s, "film")))
	seen := importFilm(t, s, "seen")
	seen.Files = nil
	must(t, s.ImportOne(ctx, seen))
	item, err := s.FindItem(ctx, "youtube", "film")
	must(t, err)
	show, tally := addShow(t, s, films, true, listed("film", "seen"))
	if tally.Have != 1 || tally.Removed != 1 || len(tally.Added) != 0 || item.ShowID != show.ID {
		t.Fatal(item.ShowID, show.ID, tally)
	}
}

func TestImportLimitsAndOldCopies(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	show, _ := addShow(t, s, films, true, nil)
	show.Keep = Keep{Days: 1, Unwatched: true}
	save(t, s, show)
	must(t, s.ImportOne(ctx, importFilm(t, s, "one")))
	item, err := s.FindItem(ctx, "youtube", "one")
	must(t, err)
	c.advance(3 * 24 * time.Hour)
	gone := expire(t, s, show.ID, nil, true)
	if len(gone) != 0 {
		t.Fatal(gone)
	}
	must(t, s.DeleteItem(ctx, item.ID))
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 2}))
	enqueue(t, s, item.ID, "youtube.com")
	job, err := s.ClaimJob(ctx, time.Minute, "", Skip{})
	must(t, err)
	must(t, s.CompleteJob(ctx, job, 2, []File{{LibraryID: 2, Path: "new.mp4", Size: 12, Kind: "media", ModifiedAt: s.now()}}))
	wantFiles(t, s, item.ID, []string{"new.mp4"}, nil)
}

func TestImportBusy(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	in := importFilm(t, s, "one")
	must(t, s.ImportOne(ctx, in))
	item, err := s.FindItem(ctx, "youtube", "one")
	must(t, err)
	must(t, s.MarkMissing(ctx, item.ID))
	in.Previous = item.ID
	in.Replaces, err = s.ListFiles(ctx, item.ID)
	must(t, err)
	change(t, s, "INSERT INTO refile(item_id,title,plan) VALUES(?, 'one', x'00')", item.ID)
	if !errors.Is(s.ImportOne(ctx, in), ErrInUse) {
		t.Fatal("imported during a move")
	}
	change(t, s, "DELETE FROM refile")
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 2}))
	enqueue(t, s, item.ID, "youtube.com")
	if !errors.Is(s.ImportOne(ctx, in), ErrInUse) {
		t.Fatal("imported during download")
	}
	files, err := s.ListFiles(ctx, item.ID)
	must(t, err)
	if len(files) != 1 || !files[0].Found {
		t.Fatal(files)
	}
}

func TestImportRetention(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	show, ids := keeping(t, s, Keep{Last: 5, Unwatched: true})
	c.advance(48 * time.Hour)
	in := importFilm(t, s, "unlisted")
	in.Media.PublishedAt = s.now()
	must(t, s.ImportOne(ctx, in))
	if gone := expire(t, s, show.ID, nil, true); len(gone) > 0 {
		t.Errorf("pushed out %v", gone)
	}
	change(t, s, "UPDATE show_entry SET wanted=0,left_out='skip' WHERE item_id=?", ids[0])
	must(t, s.MarkMissing(ctx, ids[0]))
	in = importFilm(t, s, "a")
	in.Previous = ids[0]
	in.Files[0].Size++
	var err error
	in.Replaces, err = s.ListFiles(ctx, ids[0])
	must(t, err)
	in.Media.PublishedAt = s.now()
	must(t, s.ImportOne(ctx, in))
	var left string
	must(t, s.db.QueryRow("SELECT left_out FROM show_entry WHERE item_id=? AND wanted=0", ids[0]).Scan(&left))
	if left != "skip" {
		t.Fatal(left)
	}
	change(t, s, "UPDATE show_entry SET wanted=1 WHERE item_id=?", ids[0])
	change(t, s, "UPDATE item SET route_reason='New wording' WHERE id=?", ids[0])
	show.Keep.Last = 4
	save(t, s, show)
	if gone := expire(t, s, show.ID, nil, true); len(gone) > 0 {
		t.Fatal(gone)
	}
}

func TestImportAfterDeletionReport(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	in := importFilm(t, s, "a")
	must(t, s.ImportOne(ctx, in))
	item, err := s.FindItem(ctx, "youtube", "a")
	must(t, err)
	must(t, s.MarkMissing(ctx, item.ID))
	in.Previous = item.ID
	in.Replaces, err = s.ListFiles(ctx, item.ID)
	must(t, err)
	change(t, s, "INSERT INTO deletion_item(item_id,outcome,with_files) VALUES(?,'kept',0)", item.ID)
	must(t, s.ImportOne(ctx, in))
}

func TestImportReservationRace(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	in := importFilm(t, s, "first")
	in.Folder = "Films"
	_, err := s.ClaimShowFolder(ctx, in.Library.ID, "other", []string{"Films"})
	must(t, err)
	if s.ImportOne(ctx, in) == nil {
		t.Fatal("recorded an episode without a folder")
	}
	if _, err := s.FindItem(ctx, "youtube", "first"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestImportScale(t *testing.T) {
	if isRace || testing.Short() {
		t.Skip("measure owner lookups without the race detector")
	}
	s, _ := openTest(t)
	ctx := t.Context()
	in := importFilm(t, s, "first")
	must(t, s.ImportOne(ctx, in))
	change(t, s, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<19999)
 INSERT INTO file(item_id,library_id,rel_path,kind,size,found,modified_at)
 SELECT 1,2,'Show/Season 2026/Video '||i||'.mkv','media',1000000+i,0,1 FROM n`)
	files := make([]File, 5000)
	for i := range files {
		files[i] = File{Path: "Other/" + strconv.Itoa(i), Size: int64(1000000 + i)}
	}
	start := time.Now()
	for pass := range 2 {
		owners, err := s.ImportOwners(ctx, in.Library.Path, files)
		must(t, err)
		in.Owners = owners
		for i, f := range files {
			claims := owners.Candidates(in.Library.Path, f)
			if len(claims) != min(i, 1) {
				t.Fatal(i, claims)
			}
			if pass == 1 {
				in.Files = []File{f}
				must(t, s.inTx(ctx, func(tx *sql.Tx) error { return in.checkOwners(ctx, tx) }))
			}
			if time.Since(start) > 5*time.Second {
				t.Fatalf("only reached pass %d row %d in five seconds", pass, i)
			}
		}
	}
	t.Log("owner checks", time.Since(start))
}

func TestImportNewOwnersAfterAgreement(t *testing.T) {
	for _, kind := range []string{"file", "show", "move", "job"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := openTest(t)
			ctx := t.Context()
			_, ids := keeping(t, s, Keep{})
			in := importFilm(t, s, "next")
			var err error
			in.Owners, err = s.ImportOwners(ctx, in.Library.Path, in.Files)
			must(t, err)
			switch kind {
			case "file":
				change(t, s, "INSERT INTO file(item_id,library_id,rel_path,kind,size) VALUES(?,2,'other','media',?)", ids[0], in.Files[0].Size)
			case "show":
				change(t, s, "INSERT INTO show_file(library_id,rel_path,series_key,kind,size) VALUES(2,?,'show','artwork',0)", in.Files[0].Path)
			case "job":
				change(t, s, "INSERT INTO filing_journal(job_id,entry,updated_at) SELECT id,?,1 FROM job WHERE item_id=?", []byte(`{"library_id":2,"moves":[{"to":"next.mp4"}]}`), ids[0])
			case "move":
				must(t, s.BeginMove(ctx, []MoveWork{{ID: ids[0], Target: 2, Source: 2, Title: "Other", Plan: []byte(`{"Transfers":[{"To":"next.mp4"}]}`)}}))
			}
			if !errors.Is(s.ImportOne(ctx, in), ErrInUse) {
				t.Fatal("did not recheck", kind)
			}
		})
	}
}
