package store

import (
	"errors"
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
	must(t, s.SavePassages(t.Context(), id, files, passages, true))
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
		if found, _ := search(t, s, ""); found.Unread != want {
			t.Fatalf("%d unread, want %d", found.Unread, want)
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
	must(t, s.SavePassages(ctx, id, files, []Passage{says(SubtitlePassage, "late words")}, true))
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
	if testing.Short() || isRace {
		t.Skip("fills a large database; test:go runs it once more without the race detector")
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
		if len(ids) < maxFoundVideos/2 || took > time.Second { // a laptop takes 0.08 s, and test machines are slow
			t.Errorf("%q: %d videos in %v", words, len(ids), took)
		}
	}
}

func deleteItem(t *testing.T, s *Store, id int64) {
	t.Helper()
	for _, statement := range []string{"DELETE FROM file WHERE item_id = ?", "DELETE FROM item WHERE id = ?"} {
		_, err := s.db.ExecContext(t.Context(), statement, id)
		must(t, err)
	}
}

// indexed counts the rows about a video in all parts of the index.
func indexed(t *testing.T, s *Store, id int64) (rows int) {
	t.Helper()
	must(t, s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM video_search WHERE rowid = ?1) + (SELECT COUNT(*) FROM word_search WHERE rowid = -?1)
		+ (SELECT COUNT(*) FROM passage WHERE item_id = ?1) + (SELECT COUNT(*) FROM passages_read WHERE item_id = ?1)`, id).Scan(&rows))
	return rows
}

func TestDeletedVideosLeaveTheSearch(t *testing.T) {
	for name, remove := range map[string]func(t *testing.T, s *Store, show Show, id int64){
		"deleted by a person": func(t *testing.T, s *Store, _ Show, id int64) { must(t, s.DeleteItem(t.Context(), id)) },
		"expired": func(t *testing.T, s *Store, show Show, id int64) {
			if gone := expire(t, s, show.ID, nil, true); !slices.Equal(gone, []int64{id}) {
				t.Fatalf("expired %v, want %d", gone, id)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := openTest(t)
			ctx := t.Context()
			show, all := keeping(t, s, Keep{Last: 4, Unwatched: true})
			id := all[4] // the oldest
			rename(t, s, id, "Zeppelins", "Films", "")
			passage := says(SubtitlePassage, "look at that dirigible")
			read(t, s, id, passage)
			files, err := s.ListFiles(ctx, id)
			must(t, err)
			finds := func(want bool, words ...string) {
				t.Helper()
				for _, typed := range words {
					if _, got := search(t, s, typed); slices.Contains(got, id) != want {
						t.Errorf("%q finds %v; want %d: %t", typed, got, id, want)
					}
				}
			}
			finds(true, "zeppelins", "zeppeli", "dirigible", "dirigib")

			remove(t, s, show, id)
			finds(false, "zeppelins", "zeppeli", "dirigible", "dirigib")
			// It was being read when it was deleted, and its files are still on record.
			must(t, s.SavePassages(ctx, id, files, []Passage{passage}, true))
			rename(t, s, id, "Zeppelins again", "Films", "")
			if rows := indexed(t, s, id); rows != 0 {
				t.Errorf("%d rows about it are left", rows)
			}

			// Someone asks for it again. It arrives with the files it had.
			must(t, s.WantItem(ctx, id, Route{LibraryID: 2}))
			finds(false, "zeppelins", "dirigible")
			change(t, s, "UPDATE item SET state = 'have' WHERE id = ?", id)
			finds(true, "zeppelins", "zeppeli")
			if due, err := s.NextUnread(ctx, nil); err != nil || due == 0 {
				t.Errorf("next to read: %d, %v", due, err)
			}
			read(t, s, id, passage)
			finds(true, "dirigible", "dirigib")
			for _, index := range []string{"video_search", "passage_search"} {
				change(t, s, "INSERT INTO "+index+" ("+index+") VALUES ('integrity-check')")
			}
		})
	}
}

// LeaveOut deletes items, and SQLite gives the ID of the newest one to the next.
func TestAddingAfterTheNewestIsGone(t *testing.T) {
	s, c := openTest(t)
	gone := addFiled(t, s, c, "a", "", 0, time.Minute)
	read(t, s, gone, says(SubtitlePassage, "forgotten words"))
	deleteItem(t, s, gone)
	next := addFiled(t, s, c, "b", "", 0, time.Minute)
	if next != gone {
		t.Fatalf("the test needs the same ID again: %d and %d", gone, next)
	}
	for _, words := range []string{"forgotten", "forgott"} {
		if _, got := search(t, s, words); got != nil {
			t.Errorf("%q is still found in %v", words, got)
		}
	}
	if found, _ := search(t, s, "Video b"); len(found.Videos) != 1 || found.Unread != 1 {
		t.Errorf("the new video: %+v", found)
	}
	// One whose files are still noted takes its passages along as well.
	read(t, s, next, says(SubtitlePassage, "more words"))
	_, err := s.db.ExecContext(t.Context(), "UPDATE file SET item_id = ? WHERE item_id = ?", addFiled(t, s, c, "c", "", 0, time.Minute), next)
	must(t, err)
	_, err = s.db.ExecContext(t.Context(), "DELETE FROM item WHERE id = ?", next)
	must(t, err)
	var left int
	must(t, s.db.QueryRow("SELECT (SELECT COUNT(*) FROM passage) + (SELECT COUNT(*) FROM passages_read WHERE item_id = ?)", next).Scan(&left))
	if left != 0 {
		t.Errorf("%d rows are left behind", left)
	}
	_, err = s.db.ExecContext(t.Context(), "INSERT INTO passage_search (passage_search) VALUES ('integrity-check')")
	must(t, err)
}

func TestReadingLater(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	id := addFiled(t, s, c, "a", "", 0, time.Minute)
	files, err := s.ListFiles(ctx, id)
	must(t, err)
	isDue := func() bool {
		t.Helper()
		_, err := s.NextUnread(ctx, nil)
		if err != nil && !errors.Is(err, ErrNotFound) {
			t.Fatal(err)
		}
		return err == nil
	}
	wait := firstReadWait
	for try := 1; try <= maxReadTries; try++ {
		if !isDue() {
			t.Fatalf("not due for try %d", try)
		}
		passages := []Passage{says(SubtitlePassage, "what could be read")}
		if try > 2 {
			passages = nil // worse than before, so what is known stays
		}
		must(t, s.SavePassages(ctx, id, files, passages, false))
		if isDue() {
			t.Fatalf("due again at once after try %d", try)
		}
		found, got := search(t, s, "read")
		if len(got) != 1 {
			t.Errorf("after try %d what could be read is not found", try)
		}
		if isLast := try == maxReadTries; found.Unread != 1 && !isLast || isLast && (found.Unread != 0 || found.Unreadable != 1) {
			t.Errorf("after try %d: %d unread, %d unreadable", try, found.Unread, found.Unreadable)
		}
		c.now = c.now.Add(wait - time.Minute)
		if isDue() {
			t.Errorf("due too early after try %d", try)
		}
		c.now = c.now.Add(time.Minute)
		wait *= 2
	}
	if isDue() {
		t.Error("tried for ever")
	}
	// Other files are a new beginning.
	_, err = s.db.ExecContext(ctx, "INSERT INTO file (item_id, library_id, rel_path, kind, size) VALUES (?, 1, 'new.srt', 'subtitle', 9)", id)
	must(t, err)
	if !isDue() {
		t.Error("not read again with other files")
	}
}

func TestNewArrivalsAreReadFirst(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	old := addFiled(t, s, c, "old", "", 0, time.Minute)
	newer := addFiled(t, s, c, "newer", "", 0, time.Minute)
	next := func(want int64, away ...int64) {
		t.Helper()
		if got, err := s.NextUnread(ctx, away); err != nil || got != want {
			t.Errorf("next is %d, %v, want %d", got, err, want)
		}
	}
	next(newer)
	// It waited in the queue for long, so its ID is low, but it arrived just now.
	_, err := s.db.ExecContext(ctx, "UPDATE item SET updated_at = ? WHERE id = ?", c.now.Add(time.Hour).UnixMilli(), old)
	must(t, err)
	next(old)
	_, err = s.db.ExecContext(ctx, "UPDATE item SET library_id = 2 WHERE id = ?", old)
	must(t, err)
	next(newer, 2)
}

func TestTheLineWithMostOfTheWords(t *testing.T) {
	s, c := openTest(t)
	id := addFiled(t, s, c, "a", "", 0, time.Minute)
	read(t, s, id, says(SubtitlePassage, "so the first thing", "is water", "and some tea", "the the the", "in the kettles we have", "a kettle"))
	for words, want := range map[string]time.Duration{"the kettle": 50 * time.Second, "tea kettle": 50 * time.Second, "kettle the zeb": 0, "the": 10 * time.Second} {
		found, _ := search(t, s, words)
		if want == 0 {
			if len(found.Videos) != 0 {
				t.Errorf("%q found %+v", words, found.Videos)
			}
			continue
		}
		if len(found.Videos) != 1 || found.Videos[0].Moments[0].Start != want {
			t.Errorf("%q leads to %+v, want %v", words, found.Videos, want)
		}
	}
	// Each word in a line of its own: the one that means more wins.
	read(t, s, id, says(SubtitlePassage, "so the first thing", "is water", "and finally a kettle"))
	if found, _ := search(t, s, "the kettle"); found.Videos[0].Moments[0].Start != 30*time.Second {
		t.Errorf("the line is %+v", found.Videos[0].Moments[0])
	}
}

func TestEveryBeginningOfAWord(t *testing.T) {
	s, c := openTest(t)
	titled := addFiled(t, s, c, "a", "", 0, time.Minute)
	said := addFiled(t, s, c, "b", "", 0, time.Minute)
	rename(t, s, titled, "Universités running relational m² houses", "Slow Travel", "")
	read(t, s, said, says(SubtitlePassage, "the generations were wandering"))
	for word, want := range map[string]int64{"universités": titled, "running": titled, "relational": titled, "generations": said, "wandering": said} {
		for n := range []rune(word) {
			typed := string([]rune(word)[:n+1])
			if _, got := search(t, s, typed); !slices.Contains(got, want) {
				t.Errorf("%q does not find %q", typed, word)
			}
		}
	}
	for _, words := range []string{"slow universi", "m² house", "m²"} {
		if _, got := search(t, s, words); !slices.Equal(got, []int64{titled}) {
			t.Errorf("%q found %v", words, got)
		}
	}
	rename(t, s, titled, "Boats", "Slow Travel", "")
	if _, got := search(t, s, "runni"); got != nil {
		t.Errorf("the old title is still found in %v", got)
	}
}

func TestATalkativeVideoHidesNobody(t *testing.T) {
	s, c := openTest(t)
	quiet := addFiled(t, s, c, "quiet", "", 0, time.Minute)
	loud := addFiled(t, s, c, "loud", "", 0, time.Minute)
	read(t, s, quiet, says(SubtitlePassage, "once in a long evening of talking about boats and bridges somebody said chess and nobody heard it"))
	read(t, s, loud, slices.Repeat([]Passage{says(SubtitlePassage, "chess")}, bestPassages+100)...)
	if found, got := search(t, s, "chess"); !slices.Contains(got, quiet) || found.More {
		t.Errorf("found %v, more: %v", got, found.More)
	}
	for n := range maxFoundVideos {
		addFiled(t, s, c, fmt.Sprintf("chess %d", n), "", 0, time.Minute)
	}
	if found, got := search(t, s, "chess"); len(got) != maxFoundVideos || !found.More {
		t.Errorf("found %d, more: %v", len(got), found.More)
	}
}

func TestDescriptionsCannotForgeMarks(t *testing.T) {
	s, c := openTest(t)
	id := addFiled(t, s, c, "a", "", 0, time.Minute)
	rename(t, s, id, "Boats", "Slow Travel", "a "+MatchStart+"forged"+MatchEnd+" word")
	found, _ := search(t, s, "word")
	if text := found.Videos[0].Moments[0].Text; strings.Count(text, MatchStart) != 1 {
		t.Errorf("the line is %q", text)
	}
}
