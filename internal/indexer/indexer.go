// Package indexer reads the chapters and subtitles of the videos on disk, so that a search finds what is
// said in them. It works in the background, one video after another, on whatever has not been read yet:
// new arrivals, and once everything that was filed before dlish could search.
package indexer

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"path"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/captions"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/playback"
	"github.com/jclement/dlish/internal/store"
)

const (
	// lookEvery is how soon a new arrival is read. Looking costs next to nothing.
	lookEvery = 10 * time.Second
	// retryAfter is for a disk that is away or does not answer.
	retryAfter = 10 * time.Minute
	batch      = 50

	// A passage ends at the first of these.
	passageLines = 8
	passageBytes = 240
	passageBreak = 20 * time.Second // of silence
	// maxPassages is about a day of talking.
	maxPassages = 6_000
)

// Indexer fills the store's search index.
type Indexer struct {
	store *store.Store
	tools playback.Tools
	// later holds the videos, by ID, that could not be read now, and when to try again.
	later map[int64]time.Time
}

// New returns an Indexer that does nothing until Run.
func New(db *store.Store, tools playback.Tools) *Indexer {
	return &Indexer{store: db, tools: tools, later: map[int64]time.Time{}}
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

// readAll reads every video that was not read yet, once.
func (x *Indexer) readAll(ctx context.Context) error {
	for below := int64(0); ; {
		ids, err := x.store.ListUnread(ctx, below, batch)
		if err != nil || len(ids) == 0 {
			return err
		}
		for _, id := range ids {
			below = id
			if time.Now().Before(x.later[id]) {
				continue
			}
			delete(x.later, id)
			began := time.Now()
			if err := x.read(ctx, id); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				slog.Warn("a video cannot be read for the search now", "item", id, "error", err)
				x.later[id] = time.Now().Add(retryAfter)
			}
			// Resting as long as it worked leaves the disk to those who watch and to filing.
			select {
			case <-time.After(time.Since(began)):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

// read notes what is said in one video. An error means that it is worth trying again. A file that is gone
// or damaged is not: the rest of the video is noted without it.
func (x *Indexer) read(ctx context.Context, id int64) error {
	files, err := x.store.ListFiles(ctx, id)
	if err != nil {
		return err
	}
	var passages []store.Passage
	for _, file := range files {
		var read func(context.Context, store.File) ([]store.Passage, error)
		switch name := strings.ToLower(path.Ext(file.Path)); {
		case file.Kind == string(filing.FileMedia):
			read = x.chapters
		case file.Kind == string(filing.FileSubtitle) && (name == ".srt" || name == ".vtt"):
			read = x.subtitles
		default:
			continue
		}
		more, err := read(ctx, file)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		passages = append(passages, more...)
	}
	return x.store.SavePassages(ctx, id, files, passages)
}

func (x *Indexer) chapters(ctx context.Context, file store.File) ([]store.Passage, error) {
	library, err := x.store.GetLibrary(ctx, file.LibraryID)
	if err != nil {
		return nil, err
	}
	opened, err := filing.OpenFiled(library, file.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	info, err := x.tools.Probe(ctx, opened)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("a video's chapters cannot be read", "file", file.Path, "error", err)
		}
		return nil, ctx.Err()
	}
	var passages []store.Passage
	for _, chapter := range info.Chapters {
		if chapter.Title != "" {
			line := store.Line{Start: chapter.Start, Text: chapter.Title}
			passages = append(passages, store.Passage{Kind: store.ChapterPassage, Lines: []store.Line{line}})
		}
	}
	return passages, nil
}

func (x *Indexer) subtitles(ctx context.Context, file store.File) ([]store.Passage, error) {
	library, err := x.store.GetLibrary(ctx, file.LibraryID)
	if err != nil {
		return nil, err
	}
	opened, err := filing.OpenFiled(library, file.Path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = opened.Close() }()
	cues, err := captions.Read(opened)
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
