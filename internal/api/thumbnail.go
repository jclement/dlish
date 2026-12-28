// Pictures from the sites, fetched by the server so that a browser never contacts them.
package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const (
	thumbnailMax     = 10 << 20
	thumbnailLimit   = 20 * time.Second
	thumbnailsAtOnce = 6
	thumbnailHops    = 5
)

// pictureTypes never includes SVG, which can carry scripts.
var pictureTypes = []string{"image/jpeg", "image/png", "image/webp", "image/gif"}

var errNoPicture = errors.New("there is no usable picture")

// thumbnails fetches pictures through the egress proxy.
type thumbnails struct {
	client *http.Client
	places chan struct{}
}

func newThumbnails(proxyURL string) (*thumbnails, error) {
	proxy, err := url.Parse(proxyURL)
	if err != nil {
		return nil, errors.New("the address of the egress proxy cannot be read") // it holds a credential
	}
	return &thumbnails{
		places: make(chan struct{}, thumbnailsAtOnce),
		client: &http.Client{
			Timeout:   thumbnailLimit,
			Transport: &http.Transport{Proxy: http.ProxyURL(proxy), MaxIdleConns: thumbnailsAtOnce, IdleConnTimeout: time.Minute},
			CheckRedirect: func(r *http.Request, via []*http.Request) error {
				if len(via) >= thumbnailHops {
					return errors.New("too many redirects")
				}
				_, err := ytdlp.ParseURL(r.URL.String())
				return err
			},
		},
	}, nil
}

func (t *thumbnails) fetch(ctx context.Context, link string) ([]byte, error) {
	parsed, err := ytdlp.ParseURL(link)
	if err != nil {
		return nil, err
	}
	select {
	case t.places <- struct{}{}:
		defer func() { <-t.places }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil)
	if err != nil {
		return nil, err
	}
	request.Header.Set("Accept", "image/webp,image/png,image/jpeg,image/gif")
	response, err := t.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the site answered %s", response.Status)
	}
	return readPicture(response.Body)
}

func readPicture(from io.Reader) ([]byte, error) {
	content, err := io.ReadAll(io.LimitReader(from, thumbnailMax+1))
	if err != nil {
		return nil, err
	}
	if len(content) > thumbnailMax {
		return nil, errors.New("the picture is too large")
	}
	return content, nil
}

func (s *Server) getThumbnail(w http.ResponseWriter, r *http.Request) {
	content, err := s.thumbnail(r.Context(), r.PathValue("id"))
	writePicture(w, r, content, err)
}

// writePicture answers with a picture, made smaller if the request names a width.
func writePicture(w http.ResponseWriter, r *http.Request, content []byte, err error) {
	// What the bytes are decides, not what the site or a file name says.
	kind := http.DetectContentType(content)
	if err == nil && !slices.Contains(pictureTypes, kind) {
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
			return s.thumbnails.fetch(ctx, found.probe.Media.Thumbnail)
		}
		return s.thumbnails.fetch(ctx, found.probe.Listing.Thumbnail)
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
	return s.thumbnails.fetch(ctx, item.Media.Thumbnail)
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
		picture, err := os.OpenInRoot(library.Path, filepath.FromSlash(file.Path))
		if err != nil {
			return nil, err
		}
		defer func() { _ = picture.Close() }()
		return readPicture(picture)
	}
	return nil, errNoPicture
}
