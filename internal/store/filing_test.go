package store_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

var _ filing.Journal = (*store.FilingJournal)(nil)

// The two halves together: a worker dies after filing but before recording it, its lease runs out,
// and the next worker finishes from the journal in the real database.
func TestFilingSurvivesALostWorker(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := store.Open(ctx, filepath.Join(dir, "dlish.db"), dir)
	check(err)
	defer func() { check(s.Close()) }()
	libraries, err := s.ListLibraries(ctx)
	check(err)
	shows := libraries[1]
	check(filing.InitLibrary(shows.Path))

	media := model.Media{Extractor: "youtube", ID: "dQx3", Site: "youtube.com", Title: "Descaling", Channel: "Copper Kettle",
		ChannelID: "UCxxxx", PublishedAt: time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)}
	item, _, err := s.AddItem(ctx, media, store.Route{LibraryID: shows.ID})
	check(err)
	req := filing.Request{Library: shows, Media: media, AddedAt: item.CreatedAt}
	items, err := s.AllocateEpisodes(ctx, req.SeriesKey(), false, []int64{item.ID})
	check(err)
	req.Season, req.Episode = items[0].Season, items[0].Episode
	req.ShowFolder, err = s.ClaimShowFolder(ctx, shows.ID, req.SeriesKey(), []string{"Copper Kettle [UCxxxx]"})
	check(err)
	_, _, err = s.EnqueueJob(ctx, store.NewJob{ItemID: item.ID, Site: media.Site})
	check(err)

	const shortLease = 300 * time.Millisecond
	lost, err := s.ClaimJob(ctx, shortLease, "", store.Skip{})
	check(err)
	staging, err := filing.PrepareStaging(shows, lost.ID, media)
	check(err)
	check(os.WriteFile(filepath.Join(staging, "media.mkv"), []byte("the video"), 0o644))
	first, err := filing.Apply(ctx, lost.ID, req, s.FilingJournal(lost))
	check(err)
	time.Sleep(shortLease)

	job, err := s.ClaimJob(ctx, time.Minute, "", store.Skip{})
	check(err)
	if _, err := filing.Apply(ctx, lost.ID, req, s.FilingJournal(lost)); !errors.Is(err, store.ErrLeaseLost) {
		t.Errorf("the lost worker could still file: %v", err)
	}
	second, err := filing.Apply(ctx, job.ID, req, s.FilingJournal(job))
	check(err)
	if len(second.Files) != 3 || second.Files[2] != first.Files[2] {
		t.Errorf("first %+v, second %+v", first, second)
	}
	var files []store.File
	for _, file := range second.Files {
		if !file.Shared {
			files = append(files, store.File{LibraryID: shows.ID, Path: file.Path, Kind: string(file.Kind), Size: file.Size})
		}
	}
	check(s.CompleteJob(ctx, job, shows.ID, files))
	content, err := os.ReadFile(filepath.Join(shows.Path, second.Files[2].Path))
	if err != nil || string(content) != "the video" {
		t.Errorf("video = %q, %v", content, err)
	}
}
