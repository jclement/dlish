// Searching what is on disk: titles, channels and descriptions, and the chapters and subtitles that
// internal/indexer reads from the files.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	maxSearchWords = 12
	maxFoundShows  = 6
	maxFoundVideos = 40
	maxMoments     = 3
	// bestPassages are looked at to find the videos they are in. A long video may have many of them.
	bestPassages = 600

	// MatchStart and MatchEnd stand around a found word in Moment.Text. Neither is ever in the text itself.
	MatchStart = "\x02"
	MatchEnd   = "\x03"
)

// ---- What was read from the files ----

// PassageKind is where a passage comes from.
type PassageKind string

const (
	ChapterPassage     PassageKind = "chapter"
	SubtitlePassage    PassageKind = "subtitle"
	DescriptionPassage PassageKind = "description" // only in results: it has no time
)

// Passage is a few lines that follow each other.
type Passage struct {
	Kind  PassageKind
	Lines []Line
}

// Line is something said or named at a time. Its text has no line breaks.
type Line struct {
	Start time.Duration
	Text  string
}

// ListUnread returns videos on disk whose files were not read yet, the newest first, below an ID if it is
// not zero.
func (s *Store) ListUnread(ctx context.Context, below int64, limit int) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM item WHERE state = 'have' AND library_id IS NOT NULL AND (?1 = 0 OR id < ?1)
		AND id NOT IN (SELECT item_id FROM passages_read) ORDER BY id DESC LIMIT ?2`, below, limit)
	list, err := collect(rows, err, func(row scanner) (id int64, err error) { return id, row.Scan(&id) })
	if err != nil {
		return nil, fmt.Errorf("listing videos to read: %w", err)
	}
	return list, nil
}

// SavePassages replaces what is known to be said in a video. files are those that were read: if the video
// has others by now, nothing is saved, and it stays unread.
func (s *Store) SavePassages(ctx context.Context, itemID int64, files []File, passages []Passage) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now, err := listFiles(ctx, tx, itemID)
		if err != nil || !slices.Equal(now, files) {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM passage WHERE item_id = ?", itemID); err != nil {
			return err
		}
		add, err := tx.PrepareContext(ctx, "INSERT INTO passage (item_id, kind, starts, text) VALUES (?, ?, ?, ?)")
		if err != nil {
			return err
		}
		defer func() { _ = add.Close() }()
		for _, passage := range passages {
			starts, texts := make([]int64, len(passage.Lines)), make([]string, len(passage.Lines))
			for n, line := range passage.Lines {
				starts[n], texts[n] = line.Start.Milliseconds(), plainLine(line.Text)
			}
			at, err := toJSON(starts)
			if err != nil {
				return err
			}
			if _, err := add.ExecContext(ctx, itemID, passage.Kind, at, strings.Join(texts, "\n")); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO passages_read (item_id) VALUES (?)", itemID)
		return err
	})
	if err != nil {
		return fmt.Errorf("saving what is said in item %d: %w", itemID, err)
	}
	return nil
}

// plainLine takes out line breaks and anything else that could pass for our own marks.
func plainLine(text string) string {
	return strings.Map(func(letter rune) rune {
		if unicode.IsControl(letter) {
			return ' '
		}
		return letter
	}, text)
}

// ---- Searching ----

// Moment is a line that was found, and when it is said.
type Moment struct {
	Kind  PassageKind
	Start time.Duration
	Text  string // with MatchStart and MatchEnd around the words that were found
}

// FoundVideo is a video that matches, with the lines that do.
type FoundVideo struct {
	Card
	Moments []Moment
}

// Found is what a search found, the best first.
type Found struct {
	Shows  []Card
	Videos []FoundVideo
	Unread int // videos whose chapters and subtitles are not searched yet
}

// Search looks for videos that have all the words. The last word may be unfinished.
func (s *Store) Search(ctx context.Context, words string) (Found, error) {
	var found Found
	fail := func(err error) (Found, error) { return Found{}, fmt.Errorf("searching: %w", err) }
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM item WHERE state = 'have' AND library_id IS NOT NULL
		AND id NOT IN (SELECT item_id FROM passages_read)`).Scan(&found.Unread); err != nil {
		return fail(err)
	}
	match := matchExpression(words)
	if match == "" {
		return found, nil
	}
	var err error
	if found.Shows, err = s.searchShows(ctx, words, match); err != nil {
		return fail(err)
	}
	byTitle, err := s.searchVideos(ctx, "{title} : ("+match+")")
	if err != nil {
		return fail(err)
	}
	byAnything, err := s.searchVideos(ctx, match)
	if err != nil {
		return fail(err)
	}
	said, err := s.searchPassages(ctx, match)
	if err != nil {
		return fail(err)
	}
	if found.Videos, err = s.mergeFound(ctx, found.Shows, byTitle, byAnything, said); err != nil {
		return fail(err)
	}
	return found, nil
}

// matchExpression turns what someone typed into FTS5's language. Only letters and digits get through, each
// word in quotes, so nothing typed can be an operator.
func matchExpression(typed string) string {
	words := strings.FieldsFunc(typed, func(letter rune) bool {
		return !unicode.IsLetter(letter) && !unicode.IsDigit(letter) && !unicode.IsMark(letter)
	})
	if len(words) == 0 {
		return ""
	}
	words = words[:min(len(words), maxSearchWords)]
	return `"` + strings.Join(words, `" "`) + `"*`
}

// foundIn is a video, and lines of it.
type foundIn struct {
	itemID  int64
	moments []Moment
}

func (s *Store) searchVideos(ctx context.Context, match string) ([]foundIn, error) {
	// The words around a match are only worth finding for the few rows that are returned.
	rows, err := s.db.QueryContext(ctx, `WITH best AS MATERIALIZED (
			SELECT video_search.rowid AS id, bm25(video_search, 10, 4, 1) AS score FROM video_search
			JOIN item ON item.id = video_search.rowid WHERE video_search MATCH ?1 AND item.state = 'have' AND item.library_id IS NOT NULL
			ORDER BY score LIMIT ?2)
		SELECT video_search.rowid, snippet(video_search, 2, ?3, ?4, '…', 16) FROM video_search
		JOIN best ON best.id = video_search.rowid WHERE video_search MATCH ?1 ORDER BY best.score, best.id DESC`,
		match, maxFoundVideos, MatchStart, MatchEnd)
	return collect(rows, err, func(row scanner) (foundIn, error) {
		var video foundIn
		var description string
		err := row.Scan(&video.itemID, &description)
		if strings.Contains(description, MatchStart) {
			video.moments = []Moment{{Kind: DescriptionPassage, Text: strings.Join(strings.Fields(description), " ")}}
		}
		return video, err
	})
}

func (s *Store) searchPassages(ctx context.Context, match string) ([]foundIn, error) {
	rows, err := s.db.QueryContext(ctx, `WITH best AS MATERIALIZED (
			SELECT rowid AS id, rank AS score FROM passage_search WHERE passage_search MATCH ?1 ORDER BY rank LIMIT ?2)
		SELECT passage.item_id, passage.kind, passage.starts, highlight(passage_search, 0, ?3, ?4) FROM passage_search
		JOIN best ON best.id = passage_search.rowid JOIN passage ON passage.id = best.id JOIN item ON item.id = passage.item_id
		WHERE passage_search MATCH ?1 AND item.state = 'have' AND item.library_id IS NOT NULL
		ORDER BY best.score, best.id`, match, bestPassages, MatchStart, MatchEnd)
	return collect(rows, err, func(row scanner) (foundIn, error) {
		var video foundIn
		var kind PassageKind
		var starts, text string
		if err := row.Scan(&video.itemID, &kind, &starts, &text); err != nil {
			return video, err
		}
		start, line, err := firstMatch(starts, text)
		video.moments = []Moment{{Kind: kind, Start: start, Text: line}}
		return video, err
	})
}

// firstMatch finds the first line of a passage with a found word, and when it is said.
func firstMatch(startsJSON, text string) (time.Duration, string, error) {
	var starts []int64
	if err := json.Unmarshal([]byte(startsJSON), &starts); err != nil {
		return 0, "", fmt.Errorf("reading a passage's times: %w", err)
	}
	for n, line := range strings.Split(text, "\n") {
		if n < len(starts) && strings.Contains(line, MatchStart) {
			return time.Duration(starts[n]) * time.Millisecond, line, nil
		}
	}
	return 0, "", errors.New("a passage was found without a word in it")
}

// searchShows finds shows by name. A channel's name is in the index; a playlist's is only its folder's.
func (s *Store) searchShows(ctx context.Context, words, match string) ([]Card, error) {
	type show struct {
		libraryID int64
		key       string
	}
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT item.library_id, item.series_key FROM video_search JOIN item ON item.id = video_search.rowid
		WHERE video_search MATCH ? AND item.state = 'have' AND item.series_key LIKE '%:channel%'`, "{channel} : ("+match+")")
	named, err := collect(rows, err, func(row scanner) (one show, err error) { return one, row.Scan(&one.libraryID, &one.key) })
	if err != nil {
		return nil, err
	}
	var matches []Card
	cards, _, err := s.ListCards(ctx, CardQuery{Limit: -1})
	if err != nil {
		return nil, err
	}
	folded := strings.ToLower(strings.TrimSpace(words))
	for _, card := range cards {
		if card.SeriesKey == "" {
			continue
		}
		if slices.Contains(named, show{card.LibraryID, card.SeriesKey}) || strings.Contains(strings.ToLower(card.Title), folded) {
			matches = append(matches, card)
		}
	}
	slices.SortStableFunc(matches, func(a, b Card) int { return cmp.Compare(b.Count, a.Count) })
	return matches[:min(len(matches), maxFoundShows)], nil
}

// mergeFound puts the lists behind each other, with each video once and all that was found in it.
func (s *Store) mergeFound(ctx context.Context, shows []Card, byTitle, byAnything, said []foundIn) ([]FoundVideo, error) {
	var order []int64
	moments := map[int64][]Moment{}
	isTitled := map[int64]bool{}
	for n, list := range [][]foundIn{byTitle, byAnything, said} {
		for _, one := range list {
			if _, known := moments[one.itemID]; !known {
				order = append(order, one.itemID)
			}
			moments[one.itemID] = append(moments[one.itemID], one.moments...)
			isTitled[one.itemID] = isTitled[one.itemID] || n == 0
		}
	}
	cards, err := s.cardsByID(ctx, order)
	if err != nil {
		return nil, err
	}
	var videos []FoundVideo
	for _, id := range order {
		card, isThere := cards[id]
		isInShow := slices.ContainsFunc(shows, func(show Card) bool {
			return show.SeriesKey == card.SeriesKey && show.LibraryID == card.LibraryID
		})
		// The show is in the results already. All its episodes, found only by its name, would bury the rest.
		if !isThere || isInShow && !isTitled[id] && len(moments[id]) == 0 {
			continue
		}
		if videos = append(videos, FoundVideo{Card: card, Moments: bestMoments(moments[id])}); len(videos) == maxFoundVideos {
			break
		}
	}
	return videos, nil
}

// bestMoments keeps a few lines: chapters first, and the description only if nothing is said.
func bestMoments(all []Moment) []Moment {
	place := map[PassageKind]int{ChapterPassage: 0, SubtitlePassage: 1, DescriptionPassage: 2}
	slices.SortStableFunc(all, func(a, b Moment) int { return place[a.Kind] - place[b.Kind] })
	var best []Moment
	for _, moment := range all {
		isRepeat := slices.ContainsFunc(best, func(other Moment) bool {
			return other.Text == moment.Text || moment.Kind == DescriptionPassage
		})
		if !isRepeat && len(best) < maxMoments {
			best = append(best, moment)
		}
	}
	return best
}

func (s *Store) cardsByID(ctx context.Context, ids []int64) (map[int64]Card, error) {
	wanted, err := toJSON(ids)
	if err != nil {
		return nil, err
	}
	list, err := s.videoCards(ctx, "WHERE id IN (SELECT value FROM json_each(?))", wanted)
	cards := make(map[int64]Card, len(list))
	for _, card := range list {
		cards[card.ItemID] = card
	}
	return cards, err
}
