// Package indexer reads the chapters and subtitles of the videos on disk, so that a search finds what is
// said in them. It works in the background, one video after another, on whatever has not been read yet:
// new arrivals, and once everything that was filed before dlish could search.
package indexer

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/captions"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/store"
)

const (
	// lookEvery is how soon a new arrival is read. Looking costs next to nothing.
	lookEvery = 10 * time.Second
	// awayFor is how long a library is left alone after its disk was not there.
	awayFor = 10 * time.Minute

	// A passage ends at the first of these.
	passageLines = 8
	passageBytes = 240
	passageBreak = 20 * time.Second // of silence
	// maxPassages is about a day of talking.
	maxPassages = 6_000
	// Chapter names come from whoever made the video.
	maxChapterName = 300 // bytes
	maxChapters    = 1_000
)

// Indexer fills the store's search index.
type Indexer struct {
	store *store.Store
	tools playback.Tools
	// away holds the libraries whose disk was not there, by ID, and when to look again.
	away map[int64]time.Time
}

// New returns an Indexer that does nothing until Run.
func New(db *store.Store, tools playback.Tools) *Indexer {
	return &Indexer{store: db, tools: tools, away: map[int64]time.Time{}}
}

// Run works until ctx ends.
func (x *Indexer) Run(ctx context.Context) {
	ticker := time.NewTicker(lookEvery)
	defer ticker.Stop()
	for {
		if err := x.readAll(ctx); err != nil && ctx.Err() == nil {
			slog.Error("reading chapters and subtitles for the search", "error", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

// readAll reads until nothing is due. It asks for each video by itself, so that one that arrives meanwhile is
// next, however many wait.
func (x *Indexer) readAll(ctx context.Context) error {
	for {
		id, err := x.store.NextUnread(ctx, x.libraryIDsAway())
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		began := time.Now()
		if err := x.read(ctx, id); err != nil {
			return err
		}
		// Resting as long as it worked leaves the disk to those who watch and to filing.
		select {
		case <-time.After(time.Since(began)):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func (x *Indexer) libraryIDsAway() []int64 {
	ids := []int64{}
	for id, until := range x.away {
		if time.Now().Before(until) {
			ids = append(ids, id)
		}
	}
	return ids
}

// read notes what is said in one video. A file that cannot be read now is tried again later, and the rest of
// the video is noted without it. If the disk is away, all of its library waits.
func (x *Indexer) read(ctx context.Context, id int64) error {
	files, err := x.store.ListFiles(ctx, id)
	if err != nil {
		return err
	}
	var passages []store.Passage
	isWhole := true
	for _, file := range files {
		var read func(context.Context, *os.File) ([]store.Passage, error)
		switch name := strings.ToLower(path.Ext(file.Path)); {
		case file.Kind == string(filing.FileMedia):
			read = x.chapters
		case file.Kind == string(filing.FileSubtitle) && (name == ".srt" || name == ".vtt"):
			read = subtitles
		default:
			continue
		}
		library, err := x.store.GetLibrary(ctx, file.LibraryID)
		if err != nil {
			return err
		}
		more, err := readFile(ctx, library, file, read)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case err != nil && filing.CheckMounted(library.Path) != nil: // also a share that answers with an error
			if _, isKnown := x.away[library.ID]; !isKnown {
				slog.Warn("chapters and subtitles of a library are not read while its disk is away", "library", library.Name, "error", err)
			}
			x.away[library.ID] = time.Now().Add(awayFor)
			return nil
		case err != nil:
			slog.Warn("a file cannot be read for the search now", "file", file.Path, "error", err)
			isWhole = false
		default:
			delete(x.away, library.ID)
		}
		passages = append(passages, more...)
	}
	return x.store.SavePassages(ctx, id, files, passages, isWhole)
}

func readFile(ctx context.Context, library model.Library, file store.File, read func(context.Context, *os.File) ([]store.Passage, error)) ([]store.Passage, error) {
	opened, err := filing.OpenFiled(library, file.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	return read(ctx, opened)
}

func (x *Indexer) chapters(ctx context.Context, file *os.File) ([]store.Passage, error) {
	info, err := x.tools.Probe(ctx, file)
	if errors.Is(err, playback.ErrDamaged) {
		slog.Warn("a video is damaged, so it has no chapters to search", "file", file.Name(), "error", err)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var passages []store.Passage
	for _, chapter := range info.Chapters[:min(len(info.Chapters), maxChapters)] {
		if chapter.Title != "" {
			line := store.Line{Start: chapter.Start, Text: captions.Cut(chapter.Title, maxChapterName)}
			passages = append(passages, store.Passage{Kind: store.ChapterPassage, Lines: []store.Line{line}})
		}
	}
	return passages, nil
}

func subtitles(_ context.Context, file *os.File) ([]store.Passage, error) {
	cues, err := captions.Read(file)
	if errors.Is(err, captions.ErrTooLarge) {
		return nil, nil
	}
	return passagesOf(cues), err
}

// passagesOf groups lines that follow each other.
func passagesOf(cues []captions.Cue) []store.Passage {
	var passages []store.Passage
	var lines []store.Line
	size, end := 0, time.Duration(0)
	finish := func() {
		if len(lines) > 0 {
			passages = append(passages, store.Passage{Kind: store.SubtitlePassage, Lines: lines})
		}
		lines, size = nil, 0
	}
	for _, cue := range cues {
		if len(lines) == passageLines || size >= passageBytes || cue.Start-end > passageBreak {
			finish()
		}
		if len(passages) == maxPassages {
			return passages
		}
		lines = append(lines, store.Line{Start: cue.Start, Text: cue.Text})
		size, end = size+len(cue.Text), cue.End
	}
	finish()
	return passages
}
