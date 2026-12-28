package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func says(kind PassageKind, lines ...string) Passage {
	passage := Passage{Kind: kind}
	for n, line := range lines {
		passage.Lines = append(passage.Lines, Line{Start: time.Duration(n+1) * 10 * time.Second, Text: line})
	}
	return passage
}

func read(t *testing.T, s *Store, id int64, passages ...Passage) {
	t.Helper()
	files, err := s.ListFiles(t.Context(), id)
	must(t, err)
	must(t, s.SavePassages(t.Context(), id, files, passages))
}

func rename(t *testing.T, s *Store, id int64, title, channel, description string) {
	t.Helper()
	item, err := s.GetItem(t.Context(), id)
	must(t, err)
	item.Media.Title, item.Media.Channel, item.Media.Description = title, channel, description
	must(t, s.UpdateItemMedia(t.Context(), id, item.Media))
}

func search(t *testing.T, s *Store, words string) (Found, []int64) {
	t.Helper()
	found, err := s.Search(t.Context(), words)
	must(t, err)
	var ids []int64
	for _, video := range found.Videos {
		ids = append(ids, video.ItemID)
	}
	return found, ids
}

func TestSearch(t *testing.T) {
	s, c := openTest(t)
	titled := addFiled(t, s, c, "a", "", 0, time.Minute)
	described := addFiled(t, s, c, "b", "", 0, time.Minute)
	said := addFiled(t, s, c, "c", "", 0, time.Minute)
	rename(t, s, titled, "The best Cafés of Lyon", "Slow Travel", "")
	rename(t, s, described, "A walk", "Slow Travel", "We pass a cafe, a bridge and a dog.")
	rename(t, s, said, "Boats", "Slow Travel", "")
	read(t, s, said, says(ChapterPassage, "Coffee break"),
		says(SubtitlePassage, "and then we", "sat in a little", "café by the river"))

	tests := map[string]struct {
		words string
		want  []int64
	}{
		"accents and endings, titles first": {"cafe", []int64{titled, described, said}},
		"accents typed":                     {"CAFÉS", []int64{titled, described, said}},
		"unfinished word":                   {"riv", []int64{said}},
		"words across lines":                {"little café", []int64{said}},
		"words in different columns":        {"slow lyon", []int64{titled}},
		"all words are needed":              {"cafe zebra", nil},
		"nothing typed":                     {"  ", nil},
		"operators are only words":          {`title:"cafe" OR *) NEAR(`, nil},
		"a lone quote":                      {`"`, nil},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			if _, got := search(t, s, test.words); !slices.Equal(got, test.want) {
				t.Errorf("searching %q found %v, want %v", test.words, got, test.want)
			}
		})
	}

	found, _ := search(t, s, "café")
	moment := found.Videos[2].Moments[0]
	if moment.Start != 30*time.Second || moment.Text != MatchStart+"café"+MatchEnd+" by the river" {
		t.Errorf("the line found is %+v", moment)
	}
	if moments := found.Videos[1].Moments; len(moments) != 1 || moments[0].Kind != DescriptionPassage {
		t.Errorf("a video found by its description should show where: %+v", moments)
	}
	if found.Unread != 2 {
		t.Errorf("%d videos unread, want 2", found.Unread)
	}
}

func TestSearchFindsShowsOnce(t *testing.T) {
	s, c := openTest(t)
	plain := addFiled(t, s, c, "one", kettle, 101, time.Minute)
	talks := addFiled(t, s, c, "two", kettle, 102, time.Minute)
	read(t, s, talks, says(SubtitlePassage, "a copper kettle is best"))
	found, got := search(t, s, "copper kettle")
	if len(found.Shows) != 1 || found.Shows[0].Count != 2 {
		t.Errorf("shows: %+v", found.Shows)
	}
	if !slices.Equal(got, []int64{talks}) {
		t.Errorf("found %v: want only the episode that says it, not %d too", got, plain)
	}
}

func TestReadingAgain(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	id := addFiled(t, s, c, "a", "", 0, time.Minute)
	files, err := s.ListFiles(ctx, id)
	must(t, err)
	unread := func(want int) {
		t.Helper()
		if ids, err := s.ListUnread(ctx, 0, 10); err != nil || len(ids) != want {
			t.Fatalf("unread: %v, %v, want %d", ids, err, want)
		}
	}
	unread(1)
	read(t, s, id, says(SubtitlePassage, "first words"))
	read(t, s, id, says(SubtitlePassage, "second words")) // replaces, never doubles
	unread(0)
	if _, got := search(t, s, "first"); got != nil {
		t.Errorf("old words are still found in %v", got)
	}

	// Another download brings other files. What was read from the old ones must not count for them.
	_, err = s.db.ExecContext(ctx, "DELETE FROM file WHERE item_id = ?", id)
	must(t, err)
	_, err = s.db.ExecContext(ctx, "INSERT INTO file (item_id, library_id, rel_path, kind, size) VALUES (?, 1, 'new.mkv', 'media', 9)", id)
	must(t, err)
	unread(1)
	must(t, s.SavePassages(ctx, id, files, []Passage{says(SubtitlePassage, "late words")}))
	unread(1)
	if _, got := search(t, s, "words"); got != nil {
		t.Errorf("words of files that are gone are found in %v", got)
	}
	_, err = s.db.ExecContext(ctx, "INSERT INTO passage_search (passage_search) VALUES ('integrity-check')")
	must(t, err)
}

func TestPassagesCannotForgeMarks(t *testing.T) {
	s, c := openTest(t)
	id := addFiled(t, s, c, "a", "", 0, time.Minute)
	read(t, s, id, says(SubtitlePassage, MatchStart+"forged\nline"+MatchEnd+" with a word"))
	found, _ := search(t, s, "word")
	if text := found.Videos[0].Moments[0].Text; strings.Count(text, MatchStart) != 1 || strings.Contains(text, "\n") {
		t.Errorf("the line is %q", text)
	}
}

// 5,000 videos with subtitles must answer while someone types, also for a word that is everywhere.
func TestSearchingManyVideos(t *testing.T) {
	if testing.Short() {
		t.Skip("fills a large database")
	}
	s, _ := openTest(t)
	ctx := t.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	vocabulary := strings.Fields("the river runs under a bridge while copper kettles boil and trams wait near an old market where people sell bread soup and glass boats")
	for n := range 5000 {
		_, err := tx.ExecContext(ctx, `INSERT INTO item (id, extractor, video_id, title, channel, live_status, media_json, state, library_id, route_reason, created_at, updated_at)
			VALUES (?, 'x', ?, ?, ?, '', '{"Description":"the usual words"}', 'have', 1, '', 1, ?)`, n+1, fmt.Sprint(n), fmt.Sprintf("Video %d of the river", n), fmt.Sprintf("Channel %d", n%40), n)
		must(t, err)
		for p := range 8 {
			var text strings.Builder
			for w := range 45 {
				fmt.Fprintf(&text, "%s ", vocabulary[(n*7+p*13+w*(p%5+1))%len(vocabulary)])
			}
			_, err := tx.ExecContext(ctx, "INSERT INTO passage (item_id, kind, starts, text) VALUES (?, 'subtitle', '[0]', ?)", n+1, text.String())
			must(t, err)
		}
	}
	must(t, tx.Commit())
	for _, words := range []string{"the", "kettles bridge", "r", "tram"} {
		began := time.Now()
		_, ids := search(t, s, words)
		took := time.Since(began)
		t.Logf("%q: %d videos in %v", words, len(ids), took)
		if len(ids) < maxFoundVideos/2 || took > 5*time.Second { // generous: test machines are slow
			t.Errorf("%q: %d videos in %v", words, len(ids), took)
		}
	}
}
