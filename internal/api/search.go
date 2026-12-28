package api

import (
	"net/http"
	"strings"

	"github.com/jclement/dlish/internal/store"
)

const maxSearchLength = 200

func (s *Server) getSearch(_ http.ResponseWriter, r *http.Request) (any, error) {
	words := r.URL.Query().Get("q")
	if len(words) > maxSearchLength {
		return nil, invalid("Search for fewer words.")
	}
	found, err := s.Store.Search(r.Context(), words)
	if err != nil {
		return nil, err
	}
	answer := WatchFound{Shows: showCards(found.Shows), Videos: []FoundVideo{}, Unread: found.Unread}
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
