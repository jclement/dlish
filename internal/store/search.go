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
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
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

// NextUnread returns the video to read next, the last one to arrive first, or ErrNotFound. It leaves out
// libraries that are away, and videos that could not be read a moment ago.
func (s *Store) NextUnread(ctx context.Context, away []int64) (int64, error) {
	leftOut, err := toJSON(append([]int64{}, away...)) // never null, which nothing is unequal to
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT item.id FROM item LEFT JOIN passages_read ON passages_read.item_id = item.id
		WHERE state = 'have' AND library_id IS NOT NULL AND library_id NOT IN (SELECT value FROM json_each(?1))
			AND (passages_read.item_id IS NULL OR next_at <= ?2)
		ORDER BY updated_at DESC, item.id DESC LIMIT 1`, leftOut, s.now().UnixMilli()).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("looking for a video to read: %w", translate(err))
	}
	return id, nil
}

// How long to wait before reading a video again that could not be read: twice as long each time. After the
// last try, almost a day later, only other files or a new download bring it back.
const (
	firstReadWait = 10 * time.Minute
	maxReadTries  = 8
)

// SavePassages replaces what is known to be said in a video. files are those that were read: if the video
// has others by now, nothing is saved, and it stays unread. Nor is anything saved for a video that was deleted
// meanwhile: its files stay on record until they are gone. isWhole is false if a file could not be read
// this time. Then the video will be due again later, and keeps what was read before if that was more.
func (s *Store) SavePassages(ctx context.Context, itemID int64, files []File, passages []Passage, isWhole bool) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		now, err := listFiles(ctx, tx, itemID)
		if err != nil || !slices.Equal(now, files) {
			return err
		}
		var isDeleted bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM item WHERE id = ? AND state = 'deleted')", itemID).Scan(&isDeleted); err != nil || isDeleted {
			return err
		}
		if !isWhole {
			var before int
			if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM passage WHERE item_id = ?", itemID).Scan(&before); err != nil {
				return err
			}
			if before > len(passages) {
				return s.markRead(ctx, tx, itemID, isWhole)
			}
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
		return s.markRead(ctx, tx, itemID, isWhole)
	})
	if err != nil {
		return fmt.Errorf("saving what is said in item %d: %w", itemID, err)
	}
	return nil
}

// markRead notes that a video was read, or when to try again.
func (s *Store) markRead(ctx context.Context, tx *sql.Tx, itemID int64, isWhole bool) error {
	tries, next := 0, any(nil)
	if !isWhole {
		err := tx.QueryRowContext(ctx, "SELECT tries FROM passages_read WHERE item_id = ?", itemID).Scan(&tries)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if tries++; tries < maxReadTries {
			next = s.now().Add(firstReadWait << (tries - 1)).UnixMilli()
		}
	}
	_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO passages_read (item_id, tries, next_at) VALUES (?, ?, ?)", itemID, tries, next)
	return err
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
	// More is true if other videos match as well.
	More bool
	// Unread is how many videos have chapters and subtitles still to be read, and Unreadable how many were
	// tried too often.
	Unread, Unreadable int
}

// Search looks for videos that have all the words. The last word may be unfinished.
func (s *Store) Search(ctx context.Context, words string) (Found, error) {
	var found Found
	fail := func(err error) (Found, error) { return Found{}, fmt.Errorf("searching: %w", err) }
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(CASE WHEN passages_read.item_id IS NULL OR next_at IS NOT NULL THEN 1 END),
			COUNT(CASE WHEN tries > 0 AND next_at IS NULL THEN 1 END)
		FROM item LEFT JOIN passages_read ON passages_read.item_id = item.id
		WHERE state = 'have' AND library_id IS NOT NULL`).Scan(&found.Unread, &found.Unreadable); err != nil {
		return fail(err)
	}
	match, err := s.matchExpression(ctx, words)
	if err != nil {
		return fail(err)
	}
	if match == "" {
		return found, nil
	}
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
	if found.Videos, found.More, err = s.mergeFound(ctx, found.Shows, byTitle, byAnything, said); err != nil {
		return fail(err)
	}
	return found, nil
}

// matchExpression turns what someone typed into FTS5's language. Only what FTS5 takes for a part of a word
// gets through, each word in quotes, so nothing typed can be an operator.
func (s *Store) matchExpression(ctx context.Context, typed string) (string, error) {
	words := strings.FieldsFunc(typed, func(letter rune) bool {
		return !unicode.IsLetter(letter) && !unicode.IsNumber(letter) && !unicode.IsMark(letter)
	})
	if len(words) == 0 {
		return "", nil
	}
	words = words[:min(len(words), maxSearchWords)]
	last := words[len(words)-1]
	complete, err := s.completions(ctx, last)
	if err != nil {
		return "", err
	}
	either := []string{`"` + last + `"*`}
	for _, word := range complete {
		either = append(either, `"`+word+`"`)
	}
	var match strings.Builder
	for _, word := range words[:len(words)-1] {
		match.WriteString(`"` + word + `" AND `)
	}
	return match.String() + "(" + strings.Join(either, " OR ") + ")", nil
}

const (
	// A beginning shorter than this is never longer than the stem, so the index of stems has it.
	shortestBeginning = 3
	maxCompletions    = 30
)

// completions returns words that begin like this, the most frequent first.
func (s *Store) completions(ctx context.Context, beginning string) ([]string, error) {
	folded := foldWord(beginning)
	if utf8.RuneCountInString(folded) < shortestBeginning {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, "SELECT term FROM word_list WHERE term >= ? AND term < ? ORDER BY doc DESC, term LIMIT ?",
		folded, folded+string(unicode.MaxRune), maxCompletions)
	return collect(rows, err, func(row scanner) (word string, err error) { return word, row.Scan(&word) })
}

// foldWord writes a word as the index does: small letters without accents.
func foldWord(word string) string {
	return strings.Map(func(letter rune) rune {
		if letter >= 0x300 && letter <= 0x36f { // the accents, once they stand apart
			return -1
		}
		return unicode.ToLower(letter)
	}, norm.NFD.String(word))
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
		match, maxFoundVideos+1, MatchStart, MatchEnd) // one more, to know whether there are more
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

const (
	bestOfAll = `SELECT rowid AS id, rank AS score FROM passage_search WHERE passage_search MATCH ?1 ORDER BY rank LIMIT ?2`
	// bestOfEach takes longer, as it looks up the video of every match.
	bestOfEach = `SELECT id, score FROM (
			SELECT id, score, ROW_NUMBER() OVER (PARTITION BY item_id ORDER BY score, id) AS place FROM (
				SELECT passage.id, passage.item_id, passage_search.rank AS score FROM passage_search
				JOIN passage ON passage.id = passage_search.rowid WHERE passage_search MATCH ?1)
		) WHERE place <= ?5 ORDER BY score LIMIT ?2`
)

// searchPassages finds lines. One video that keeps saying a word may have all of the best ones. If so, it
// looks again and takes only a few of each.
func (s *Store) searchPassages(ctx context.Context, match string) ([]foundIn, error) {
	said, isFull, err := s.bestPassages(ctx, bestOfAll, match)
	if err != nil || !isFull {
		return said, err
	}
	videos := map[int64]bool{}
	for _, one := range said {
		videos[one.itemID] = true
	}
	if len(videos) > maxFoundVideos {
		return said, nil
	}
	said, _, err = s.bestPassages(ctx, bestOfEach, match)
	return said, err
}

// bestPassages reads the passages that best names. isFull means that there may be others.
func (s *Store) bestPassages(ctx context.Context, best, match string) (said []foundIn, isFull bool, err error) {
	rows, err := s.db.QueryContext(ctx, `WITH best AS MATERIALIZED (`+best+`)
		SELECT passage.item_id, passage.kind, passage.starts, highlight(passage_search, 0, ?3, ?4), (SELECT COUNT(*) FROM best)
		FROM passage_search
		JOIN best ON best.id = passage_search.rowid JOIN passage ON passage.id = best.id JOIN item ON item.id = passage.item_id
		WHERE passage_search MATCH ?1 AND item.state = 'have' AND item.library_id IS NOT NULL
		ORDER BY best.score, best.id`, match, bestPassages, MatchStart, MatchEnd, maxMoments)
	said, err = collect(rows, err, func(row scanner) (foundIn, error) {
		var video foundIn
		var kind PassageKind
		var starts, text string
		var count int
		if err := row.Scan(&video.itemID, &kind, &starts, &text, &count); err != nil {
			return video, err
		}
		isFull = count == bestPassages
		start, line, err := bestLine(starts, text)
		video.moments = []Moment{{Kind: kind, Start: start, Text: line}}
		return video, err
	})
	return said, isFull, err
}

// bestLine finds the line of a passage that says most of what was looked for, and when. Lines are compared
// by the letters of their different found words, so that "kettle" counts for more than "the".
func bestLine(startsJSON, text string) (time.Duration, string, error) {
	var starts []int64
	if err := json.Unmarshal([]byte(startsJSON), &starts); err != nil {
		return 0, "", fmt.Errorf("reading a passage's times: %w", err)
	}
	best, most := -1, 0
	lines := strings.Split(text, "\n")
	for n, line := range lines {
		if letters := foundLetters(line); n < len(starts) && letters > most {
			best, most = n, letters
		}
	}
	if best < 0 {
		return 0, "", errors.New("a passage was found without a word in it")
	}
	return time.Duration(starts[best]) * time.Millisecond, lines[best], nil
}

func foundLetters(marked string) int {
	letters, seen := 0, map[string]bool{}
	for _, after := range strings.Split(marked, MatchStart)[1:] {
		word, _, _ := strings.Cut(after, MatchEnd)
		if word = foldWord(word); !seen[word] {
			seen[word] = true
			letters += utf8.RuneCountInString(word)
		}
	}
	return letters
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
	archived, _, err := s.ListCards(ctx, CardQuery{Limit: -1, Archived: true})
	if err != nil {
		return nil, err
	}
	folded := strings.ToLower(strings.TrimSpace(words))
	for _, card := range append(cards, archived...) {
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
func (s *Store) mergeFound(ctx context.Context, shows []Card, byTitle, byAnything, said []foundIn) (videos []FoundVideo, more bool, err error) {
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
		return nil, false, err
	}
	for _, id := range order {
		card, isThere := cards[id]
		isInShow := slices.ContainsFunc(shows, func(show Card) bool {
			return show.SeriesKey == card.SeriesKey && show.LibraryID == card.LibraryID
		})
		// The show is in the results already. All its episodes, found only by its name, would bury the rest.
		if !isThere || isInShow && !isTitled[id] && len(moments[id]) == 0 {
			continue
		}
		if len(videos) == maxFoundVideos {
			return videos, true, nil
		}
		videos = append(videos, FoundVideo{Card: card, Moments: bestMoments(moments[id])})
	}
	return videos, false, nil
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
