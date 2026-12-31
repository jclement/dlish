package api

import (
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/jclement/dlish/internal/store"
)

const (
	maxSearchLength = 200 // letters, of any language
	// searchesAtOnce leaves most of the processor to the rest. A page that types on gives up its older searches.
	searchesAtOnce = 2
)

func (s *Server) getSearch(_ http.ResponseWriter, r *http.Request) (any, error) {
	words := r.URL.Query().Get("q")
	if utf8.RuneCountInString(words) > maxSearchLength {
		return nil, invalid("Search for fewer words.")
	}
	select {
	case s.searches <- struct{}{}:
		defer func() { <-s.searches }()
	case <-r.Context().Done():
		return nil, r.Context().Err()
	}
	found, err := s.Store.Search(r.Context(), words)
	if err != nil {
		return nil, err
	}
	answer := WatchFound{Shows: showCards(found.Shows), Videos: []FoundVideo{}, Unread: found.Unread, Unreadable: found.Unreadable, More: found.More}
	for i, show := range found.Shows {
		answer.Shows[i].Episodes, answer.Shows[i].Unwatched = show.Count, show.Unwatched
	}
	for _, video := range found.Videos {
		moments := []Moment{}
		for _, moment := range video.Moments {
			moments = append(moments, Moment{Kind: string(moment.Kind), StartSeconds: moment.Start.Seconds(), Text: textParts(moment.Text)})
		}
		answer.Videos = append(answer.Videos, FoundVideo{Video: showCard(video.Card), Moments: moments})
	}
	return answer, nil
}

// textParts splits a line at the marks around the words that were found.
func textParts(marked string) []TextPart {
	parts := []TextPart{}
	add := func(text string, isMatch bool) {
		if text != "" {
			parts = append(parts, TextPart{Text: text, IsMatch: isMatch})
		}
	}
	for marked != "" {
		before, after, _ := strings.Cut(marked, store.MatchStart)
		match, rest, _ := strings.Cut(after, store.MatchEnd)
		add(strings.ReplaceAll(before, store.MatchEnd, ""), false)
		add(match, true)
		marked = rest
	}
	return parts
}
