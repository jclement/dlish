// Asking for subtitles of videos that are on disk.
package api

import (
	"context"
	"net/http"

	"github.com/jclement/dlish/internal/store"
)

// readSubtitles reads which video, subscription or library is meant, and what is wanted for it.
func readSubtitles(r *http.Request) (id int64, want store.Subtitles, err error) {
	if id, err = pathID(r); err != nil {
		return 0, want, err
	}
	given, err := decode[SubtitlesRequest](r)
	return id, store.Subtitles{Langs: given.Languages, Auto: given.Auto}, err
}

func (s *Server) postSubtitles(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, want, err := readSubtitles(r)
	if err != nil {
		return nil, err
	}
	if err := s.Queue.GetSubtitles(r.Context(), id, want); err != nil {
		return nil, err
	}
	return s.itemByID(r.Context(), id)
}

func (s *Server) postShowSubtitles(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, want, err := readSubtitles(r)
	if err != nil {
		return nil, err
	}
	if _, err := s.subscribed(r.Context(), id); err != nil {
		return nil, err
	}
	return s.askSubtitles(r.Context(), store.Shelf{ShowID: id}, want)
}

func (s *Server) postLibrarySubtitles(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, want, err := readSubtitles(r)
	if err != nil {
		return nil, err
	}
	if _, err := s.Store.GetLibrary(r.Context(), id); err != nil {
		return nil, err
	}
	return s.askSubtitles(r.Context(), store.Shelf{LibraryID: id}, want)
}

func (s *Server) askSubtitles(ctx context.Context, of store.Shelf, want store.Subtitles) (any, error) {
	asked, err := s.Queue.GetAllSubtitles(ctx, of, want)
	return AskedSubtitles{QueuedCount: asked.Queued, KnownCount: asked.Known}, err
}
