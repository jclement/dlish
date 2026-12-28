// A channel's own pictures, for its folder in a library.
package queue

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/picture"
)

// artworkTypes are those Jellyfin shows. A GIF is not one.
var artworkTypes = []string{"jpg", "png", "webp"}

// addArtwork puts a channel's poster and fanart beside a finished download, for filing to take along, if
// the show's folder lacks them. A video is worth more than its channel's picture, so a failure is only
// logged, and the next video tries again.
func (q *Queue) addArtwork(r *run, library model.Library, dir string) {
	if err := q.fetchArtwork(r, library, dir); err != nil && r.ctx.Err() == nil {
		slog.Warn("fetching the pictures of a channel", "show", r.item.ShowID, "error", err)
	}
}

func (q *Queue) fetchArtwork(r *run, library model.Library, dir string) error {
	listing, err := q.listingOf(r.ctx, r.item)
	if err != nil || listing == nil || listing.Source != model.SourceChannel || library.Layout != model.LayoutShow {
		return err
	}
	request := filing.Request{Library: library, Media: r.item.Media, Playlist: listing}
	folder, err := q.Store.PreviewShowFolder(r.ctx, library.ID, request.SeriesKey(), request.ShowFolders())
	if err != nil || folder == "" {
		return err
	}
	for name, link := range map[string]string{"poster": listing.Poster, "fanart": listing.Fanart} {
		if link == "" {
			continue
		}
		if hasOne, err := filing.HasArtwork(library, folder, name); err != nil {
			return err
		} else if hasOne {
			continue
		}
		content, err := q.readPicture(r.ctx, link)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		extension := picture.Extension(content)
		if !slices.Contains(artworkTypes, extension) {
			return fmt.Errorf("%s: it is not a picture that can be used", name)
		}
		if err := os.WriteFile(filepath.Join(dir, name+"."+extension), content, 0o644); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}
