// Pictures from the sites, fetched by the server so that a browser never contacts them.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/picture"
	"github.com/jclement/dlish/internal/store"
)

var errNoPicture = errors.New("there is no usable picture")

func (s *Server) getThumbnail(w http.ResponseWriter, r *http.Request) {
	content, err := s.thumbnail(r.Context(), r.PathValue("id"))
	writePicture(w, r, content, err)
}

// writePicture answers with a picture, made smaller if the request names a width.
func writePicture(w http.ResponseWriter, r *http.Request, content []byte, err error) {
	// What the bytes are decides, not what the site or a file name says.
	kind := http.DetectContentType(content)
	if err == nil && picture.Extension(content) == "" {
		err = errNoPicture
	}
	if err != nil {
		if r.Context().Err() == nil && !errors.Is(err, store.ErrNotFound) {
			slog.Debug("fetching a thumbnail", "error", err)
		}
		writeError(w, notFound("There is no picture for this."))
		return
	}
	if smaller := shrink(content, r.URL.Query().Get("width")); smaller != nil {
		content, kind = smaller, "image/jpeg"
	}
	header := w.Header()
	header.Set("Content-Type", kind)
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	header.Set("Content-Disposition", "inline")
	header.Set("Cache-Control", "private, max-age=86400")
	_, _ = w.Write(content)
}

func (s *Server) thumbnail(ctx context.Context, id string) ([]byte, error) {
	if found, ok := s.lookups.get(id); ok {
		if found.probe.Media != nil {
			return s.pictures.Fetch(ctx, found.probe.Media.Thumbnail)
		}
		return s.pictures.Fetch(ctx, found.probe.Listing.Thumbnail)
	}
	number, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return nil, store.ErrNotFound
	}
	item, err := s.Store.GetItem(ctx, number)
	if err != nil {
		return nil, err
	}
	if content, err := s.filedThumbnail(ctx, item.ID); err == nil {
		return content, nil
	}
	return s.pictures.Fetch(ctx, item.Media.Thumbnail)
}

// filedThumbnail reads the picture beside a video, which outlives the site's.
func (s *Server) filedThumbnail(ctx context.Context, itemID int64) ([]byte, error) {
	files, err := s.Store.ListFiles(ctx, itemID)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Kind != string(filing.FileThumbnail) {
			continue
		}
		library, err := s.Store.GetLibrary(ctx, file.LibraryID)
		if err != nil {
			return nil, err
		}
		found, err := os.OpenInRoot(library.Path, filepath.FromSlash(file.Path))
		if err != nil {
			return nil, err
		}
		defer func() { _ = found.Close() }()
		return picture.Read(found)
	}
	return nil, errNoPicture
}
