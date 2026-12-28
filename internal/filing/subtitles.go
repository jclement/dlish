// Putting subtitles beside a video that was filed earlier.
package filing

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"

	"github.com/jclement/dlish/internal/model"
)

// ErrVideoGone means that the video subtitles are for is not where it was filed.
var ErrVideoGone = errors.New("the video is not where dlish put it")

// AddSubtitles moves the subtitles in a job's staging folder beside the video at videoPath, which is relative to
// the library, under the names they would have got with it. It returns them, and none if there were none. A file
// that is there already stays as it is and is returned as Found. Nothing else changes.
//
// The journal works as for Apply: call it again after any failure or crash, and delete the entry when the result
// is recorded.
func AddSubtitles(ctx context.Context, job int64, library model.Library, media model.Media, videoPath string, journal Journal) ([]File, error) {
	root, err := openLibrary(library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return newFiler(root, journal).addSubtitles(ctx, stagingDir(job, media), library, videoPath)
}

func (f *filer) addSubtitles(ctx context.Context, staging string, library model.Library, videoPath string) ([]File, error) {
	entry, resumed, err := f.load(ctx, library)
	if err != nil {
		return nil, err
	}
	if !resumed {
		moves, err := f.planSubtitles(staging, videoPath)
		if err != nil {
			return nil, err
		}
		if len(moves) == 0 {
			return nil, f.root.RemoveAll(staging)
		}
		entry = journalEntry{LibraryID: library.ID, Staging: staging, Moves: moves}
	}
	result, err := f.carryOut(ctx, entry, resumed)
	return result.Files, err
}

// planSubtitles names each staged subtitle after the video.
func (f *filer) planSubtitles(staging, videoPath string) ([]Move, error) {
	if info, err := f.root.Lstat(videoPath); errors.Is(err, fs.ErrNotExist) || err == nil && !info.Mode().IsRegular() {
		return nil, ErrVideoGone
	} else if err != nil {
		return nil, fmt.Errorf("looking for the video: %w", err)
	}
	names, _, err := f.listStaging(staging)
	if err != nil {
		return nil, err
	}
	base, _, _ := cutLast(videoPath, ".")
	taken := map[string]bool{}
	var moves []Move
	for _, name := range names {
		kind, suffix, known := identify(name)
		if !known || kind != FileSubtitle || taken[foldKey(suffix)] {
			continue
		}
		info, err := f.root.Lstat(path.Join(staging, name))
		if err != nil {
			return nil, fmt.Errorf("reading staged file: %w", err)
		}
		if info.Size() == 0 {
			continue
		}
		taken[foldKey(suffix)] = true
		moves = append(moves, Move{From: name, To: base + suffix, Kind: kind, KeepExisting: true, Size: info.Size()})
	}
	return moves, nil
}
