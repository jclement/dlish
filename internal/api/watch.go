// Browsing what is on disk, and remembering what was watched.
package api

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/picture"
	"github.com/jclement/dlish/internal/store"
)

const (
	cardsPerPage = 48
	frontCards   = 12
	maxMarked    = 20_000 // episodes of one show
	maxShowNFO   = 1 << 20
	longestVideo = 1000 * time.Hour
)

func showCard(card store.Card) WatchCard {
	shown := WatchCard{GroupID: card.GroupID, Archived: card.Archived, ShowArchived: card.ShowArchived,
		ItemID: card.ItemID, LibraryID: card.LibraryID, ShowKey: card.SeriesKey, Title: card.Title, Channel: card.Channel,
		Season: card.Season, Episode: card.Episode, DurationSeconds: int64(card.Duration.Seconds()), ArrivedAt: card.ArrivedAt,
		PositionSeconds: int64(card.Position.Seconds()), Watched: card.Watched,
		Thumbnail: prefix + "/thumbnails/" + strconv.FormatInt(card.ItemID, 10),
	}
	if !card.Published.IsZero() {
		shown.PublishedAt = &card.Published
	}
	return shown
}

func showCards(cards []store.Card) []WatchCard {
	shown := make([]WatchCard, len(cards))
	for i, card := range cards {
		shown[i] = showCard(card)
	}
	return shown
}

func (s *Server) getWatchFront(_ http.ResponseWriter, r *http.Request) (any, error) {
	started, err := s.Store.ListStarted(r.Context(), frontCards)
	if err != nil {
		return nil, err
	}
	newest, err := s.Store.ListNewest(r.Context(), frontCards)
	return WatchFront{Started: showCards(started), Newest: showCards(newest)}, err
}

func (s *Server) getWatchCards(_ http.ResponseWriter, r *http.Request) (any, error) {
	asked := r.URL.Query()
	number, err := pageNumber(asked)
	if err != nil {
		return nil, err
	}
	query := store.CardQuery{Unwatched: asked.Get("unwatched") == "true", Order: store.CardOrder(asked.Get("sort")),
		Limit: cardsPerPage, Offset: (number - 1) * cardsPerPage}
	if query.LibraryID, err = libraryNumber(asked); err != nil {
		return nil, err
	}
	switch asked.Get("watched") {
	case "yes":
		query.Watched = true
		query.Unwatched = false
	case "no":
		query.Unwatched = true
	case "":
	default:
		return nil, invalid("Choose yes or no for watched.")
	}
	query.Archived = asked.Get("archived") == "true"
	if group := asked.Get("group"); group == "none" {
		query.Ungrouped = true
	} else if group != "" {
		query.GroupID, err = strconv.ParseInt(group, 10, 64)
		if err != nil || query.GroupID <= 0 {
			return nil, invalid("Choose a group.")
		}
	}
	switch query.Order {
	case "", store.NewestFirst, store.ByTitle, store.LongestFirst:
	default:
		return nil, invalid("Sort by newest, title or longest.")
	}
	cards, total, err := s.Store.ListCards(r.Context(), query)
	if err != nil {
		return nil, err
	}
	shown := showCards(cards)
	if query.Ungrouped && asked.Get("channels") == "true" {
		keys, err := s.Store.SortChannels(r.Context(), cards)
		if err != nil {
			return nil, err
		}
		for i := range shown {
			shown[i].ChannelKey = keys[shown[i].ItemID]
		}
	}
	for i, card := range cards {
		if card.SeriesKey != "" {
			shown[i].Episodes, shown[i].Unwatched = card.Count, card.Unwatched
		}
	}
	return page{shown, Meta{Total: total, Page: number, PerPage: cardsPerPage}}, nil
}

func pageNumber(asked url.Values) (int, error) {
	text := asked.Get("page")
	if text == "" {
		return 1, nil
	}
	number, err := strconv.Atoi(text)
	if err != nil || number < 1 || number > 1_000_000 {
		return 0, invalid("The page must be a number from 1.")
	}
	return number, nil
}

func libraryNumber(asked url.Values) (int64, error) {
	text := asked.Get("library")
	if text == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(text, 10, 64)
	if err != nil {
		return 0, invalid("The library must be a number.")
	}
	return id, nil
}

// ---- Shows ----

func (s *Server) getShow(_ http.ResponseWriter, r *http.Request) (any, error) {
	show, err := s.showAsked(r)
	if errors.Is(err, store.ErrNotFound) {
		return nil, notFound("There is no such show, or none of its episodes is on disk any more.")
	}
	if err != nil {
		return nil, err
	}
	shown := WatchShow{GroupID: show.GroupID, Archived: show.Archived, LibraryID: show.LibraryID, Key: show.SeriesKey, Title: show.Title, Episodes: showCards(show.Episodes), NextID: show.NextID}
	library, err := s.Store.GetLibrary(r.Context(), show.LibraryID)
	if err != nil {
		return nil, err
	}
	places, err := s.Store.ShowPlaces(r.Context())
	if err != nil {
		return nil, err
	}
	for id, place := range places {
		if place == (store.ShowPlace{LibraryID: show.LibraryID, SeriesKey: show.SeriesKey}) {
			shown.SubscriptionID = max(shown.SubscriptionID, id) // of several, always the same one
		}
	}
	// Without its disk the page still lists everything, only plainer.
	shown.Description = showPlot(library, show.Folder)
	for kind, link := range map[string]*string{"fanart": &shown.Fanart, "poster": &shown.Poster} {
		if picture, err := openArtwork(library, show.Folder, kind); err == nil {
			_ = picture.Close()
			*link = prefix + "/shows/artwork?" + url.Values{"library": {strconv.FormatInt(library.ID, 10)}, "key": {show.SeriesKey}, "kind": {kind}}.Encode()
		}
	}
	return shown, nil
}

func (s *Server) showAsked(r *http.Request) (store.FiledShow, error) {
	library, err := libraryNumber(r.URL.Query())
	if err != nil {
		return store.FiledShow{}, err
	}
	return s.Store.GetFiledShow(r.Context(), library, r.URL.Query().Get("key"))
}

func showPlot(library model.Library, folder string) string {
	file, err := filing.OpenFiled(library, path.Join(folder, "tvshow.nfo"))
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	var nfo struct {
		Plot string `xml:"plot"`
	}
	if xml.NewDecoder(io.LimitReader(file, maxShowNFO)).Decode(&nfo) != nil {
		return ""
	}
	return strings.TrimSpace(nfo.Plot)
}

func openArtwork(library model.Library, folder, kind string) (io.ReadCloser, error) {
	var failed error
	for _, extension := range []string{"jpg", "png", "webp", "jpeg"} {
		file, err := filing.OpenFiled(library, path.Join(folder, kind+"."+extension))
		if err == nil {
			return file, nil
		}
		failed = err
	}
	return nil, failed
}

func (s *Server) getArtwork(w http.ResponseWriter, r *http.Request) {
	kind := r.URL.Query().Get("kind")
	show, err := s.showAsked(r)
	if err == nil && kind != "poster" && kind != "fanart" {
		err = errNoPicture
	}
	var content []byte
	if err == nil {
		content, err = s.artwork(r, show, kind)
	}
	writePicture(w, r, content, err)
}

func (s *Server) artwork(r *http.Request, show store.FiledShow, kind string) ([]byte, error) {
	library, err := s.Store.GetLibrary(r.Context(), show.LibraryID)
	if err != nil {
		return nil, err
	}
	file, err := openArtwork(library, show.Folder, kind)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	return picture.Read(file)
}

// ---- Progress ----

func (s *Server) putProgress(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	report, err := decode[ProgressReport](r)
	if err != nil {
		return nil, err
	}
	limit := longestVideo.Seconds()
	if !(report.PositionSeconds >= 0 && report.PositionSeconds <= limit && report.DurationSeconds >= 0 && report.DurationSeconds <= limit) {
		return nil, invalid("That is not a time in a video.")
	}
	// A browser can buffer the whole file well before it finishes playing.
	if done, ok := s.Queue.Playing(id); ok {
		time.AfterFunc(30*time.Second, done)
	}
	watched, err := s.Store.SaveProgress(r.Context(), id, inDuration(report.PositionSeconds), inDuration(report.DurationSeconds))
	return ProgressSaved{Watched: watched}, err
}

func inDuration(seconds float64) time.Duration { return time.Duration(seconds * float64(time.Second)) }

func (s *Server) putWatched(_ http.ResponseWriter, r *http.Request) (any, error) {
	mark, err := decode[WatchedMark](r)
	if err != nil {
		return nil, err
	}
	if len(mark.ItemIDs) == 0 || len(mark.ItemIDs) > maxMarked {
		return nil, invalid(fmt.Sprintf("Mark between 1 and %d videos at once.", maxMarked))
	}
	return nil, s.Store.SetWatched(r.Context(), mark.ItemIDs, mark.Watched)
}
