package indexer

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/store"
)

// Whoever made the video chose its chapters, so neither their names nor their number is trusted.
func TestChaptersAreCut(t *testing.T) {
	var chapters []string
	for range maxChapters + 5 {
		chapters = append(chapters, fmt.Sprintf(`{"start_time":"1","tags":{"title":%q}}`, strings.Repeat("ä", maxChapterName)))
	}
	tools := playback.Tools{FFprobe: filepath.Join(t.TempDir(), "ffprobe")}
	answer := `{"streams":[{"codec_type":"audio","codec_name":"opus"}],"format":{"duration":"9"},"chapters":[` + strings.Join(chapters, ",") + "]}"
	if err := os.WriteFile(tools.FFprobe, []byte("#!/bin/sh\ncat <<'END'\n"+answer+"\nEND\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(tools.FFprobe)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	passages, err := New(nil, tools).chapters(t.Context(), file)
	if err != nil || len(passages) != maxChapters {
		t.Fatalf("%d chapters, %v", len(passages), err)
	}
	if name := passages[0].Lines[0].Text; len(name) > maxChapterName || strings.Trim(name, "ä") != "" {
		t.Errorf("a name of %d bytes, ending in %q", len(name), name[len(name)-3:])
	}
}

// Its library is asked once, not every video in it.
func TestALibraryThatIsAway(t *testing.T) {
	broken := filepath.Join(t.TempDir(), "broken")
	if err := os.WriteFile(broken, nil, 0o600); err != nil { // opening it as a folder is an error, as on a share that is down
		t.Fatal(err)
	}
	for name, folder := range map[string]string{"gone": filepath.Join(t.TempDir(), "gone"), "broken": broken} {
		t.Run(name, func(t *testing.T) { testAway(t, folder) })
	}
}

func testAway(t *testing.T, folder string) {
	t.Helper()
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	db := libraryWith(t, folder, 5)
	x := New(db, playback.Tools{})
	for range 3 {
		if err := x.readAll(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if lines := strings.Count(log.String(), "\n"); lines != 1 {
		t.Errorf("%d lines in the log:\n%s", lines, log.String())
	}
	if _, err := db.NextUnread(t.Context(), nil); err != nil {
		t.Errorf("a try was used up: %v", err)
	}
	if found, err := db.Search(t.Context(), ""); err != nil || found.Unread != 5 {
		t.Errorf("unread: %+v, %v", found, err)
	}
}

// libraryWith returns a store with this many videos in a library at this folder.
func libraryWith(t *testing.T, folder string, videos int) *store.Store {
	t.Helper()
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(ctx, filepath.Join(t.TempDir(), "dlish.db"), folder)
	must(err)
	t.Cleanup(func() { must(db.Close()) })
	libraries, err := db.ListLibraries(ctx)
	must(err)
	for n := range videos {
		item, _, err := db.AddItem(ctx, model.Media{Extractor: "x", ID: fmt.Sprint(n), Title: "A video"}, store.Route{LibraryID: libraries[0].ID})
		must(err)
		_, _, err = db.EnqueueJob(ctx, store.NewJob{ItemID: item.ID, Site: "x.test"})
		must(err)
		job, err := db.ClaimJob(ctx, time.Minute, "1", store.Skip{})
		must(err)
		must(db.CompleteJob(ctx, job, libraries[0].ID, []store.File{{LibraryID: libraries[0].ID, Path: fmt.Sprintf("%d.mkv", n), Kind: "media", Size: 1}}))
	}
	return db
}
