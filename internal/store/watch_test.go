package store

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const kettleFolder = "Copper Kettle [UCxxxx]"

// addFiled adds a video that is on disk. series is empty for a single video.
func addFiled(t *testing.T, s *Store, c *clock, id, series string, episode int, length time.Duration) int64 {
	t.Helper()
	c.now = c.now.Add(time.Minute)
	ctx := t.Context()
	item, _, err := s.AddItem(ctx, model.Media{Extractor: "youtube", ID: id, Title: "Video " + id, Channel: "Copper Kettle",
		Duration: length, PublishedAt: c.now}, Route{LibraryID: 1})
	must(t, err)
	var key, season, number any
	if series != "" {
		key, season, number = series, 2026, episode
		_, err := s.db.ExecContext(ctx, "INSERT OR IGNORE INTO show_folder (library_id, series_key, folder, folder_key) VALUES (1, ?, ?, ?)",
			series, kettleFolder, kettleFolder)
		must(t, err)
	}
	_, err = s.db.ExecContext(ctx, "UPDATE item SET state = 'have', series_key = ?, season = ?, episode = ? WHERE id = ?", key, season, number, item.ID)
	must(t, err)
	_, err = s.db.ExecContext(ctx, "INSERT INTO file (item_id, library_id, rel_path, kind, size) VALUES (?, 1, ?, 'media', 9)", item.ID, id+".mkv")
	must(t, err)
	return item.ID
}

func ids(cards []Card) []int64 {
	var list []int64
	for _, card := range cards {
		list = append(list, card.ItemID)
	}
	return list
}

func TestCards(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	first := addFiled(t, s, c, "one", kettle, 101, time.Minute)
	single := addFiled(t, s, c, "Single", "", 0, 3*time.Minute)
	second := addFiled(t, s, c, "two", kettle, 102, time.Minute)
	addItem(t, s, "wanted", boxingDay) // not on disk, so never shown

	list := func(query CardQuery) []Card {
		t.Helper()
		cards, total, err := s.ListCards(ctx, query)
		must(t, err)
		if query.Limit == 0 && total != len(cards) {
			t.Errorf("%d cards, but a total of %d", len(cards), total)
		}
		return cards
	}
	cards := list(CardQuery{})
	if len(cards) != 2 || cards[0].ItemID != second || cards[1].ItemID != single {
		t.Fatalf("newest first: %+v", cards)
	}
	show := cards[0]
	if show.SeriesKey != kettle || show.Title != "Copper Kettle" || show.Count != 2 || show.Unwatched != 2 || show.Duration != 2*time.Minute || show.Watched {
		t.Errorf("the show is %+v", show)
	}
	if cards[1].SeriesKey != "" || cards[1].Title != "Video Single" || cards[1].Duration != 3*time.Minute {
		t.Errorf("the single video is %+v", cards[1])
	}
	if got := ids(list(CardQuery{Order: LongestFirst})); !slices.Equal(got, []int64{single, second}) {
		t.Errorf("longest first: %v", got)
	}
	if got := ids(list(CardQuery{Order: ByTitle})); !slices.Equal(got, []int64{second, single}) {
		t.Errorf("by title: %v", got)
	}
	if got := list(CardQuery{LibraryID: 2}); len(got) != 0 {
		t.Errorf("another library has %v", got)
	}
	cards, total, err := s.ListCards(ctx, CardQuery{Offset: 1, Limit: 1})
	must(t, err)
	if total != 2 || !slices.Equal(ids(cards), []int64{single}) {
		t.Errorf("the second page is %v of %d", ids(cards), total)
	}

	must(t, s.SetWatched(ctx, []int64{single, first}, true))
	if got := list(CardQuery{Unwatched: true}); len(got) != 1 || got[0].Unwatched != 1 {
		t.Errorf("unwatched: %+v", got)
	}
	must(t, s.SetWatched(ctx, []int64{second}, true))
	if got := list(CardQuery{}); !got[0].Watched {
		t.Errorf("a show seen whole is %+v", got[0])
	}
	newest, err := s.ListNewest(ctx, 2)
	must(t, err)
	if !slices.Equal(ids(newest), []int64{second, single}) || newest[0].Title != "Video two" || newest[0].SeriesKey != kettle {
		t.Errorf("newest: %+v", newest)
	}
}

func TestProgress(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	id := addFiled(t, s, c, "a", "", 0, 100*time.Second)
	other := addFiled(t, s, c, "b", "", 0, 100*time.Second)
	for _, step := range []struct {
		at, position time.Duration
		watched      bool // from now on
	}{
		{5 * time.Second, 0, false}, // barely begun
		{50 * time.Second, 50 * time.Second, false},
		{90 * time.Second, 0, true},
		{40 * time.Second, 40 * time.Second, true}, // again: still watched
	} {
		finished, err := s.SaveProgress(ctx, id, step.at, 100*time.Second)
		must(t, err)
		video, err := s.GetPlayable(ctx, id)
		must(t, err)
		if video.Card.Position != step.position || video.Card.Watched != step.watched || finished != (step.at >= 90*time.Second) {
			t.Errorf("at %v: finished %v, %+v", step.at, finished, video.Card)
		}
	}
	c.now = c.now.Add(time.Minute)
	_, err := s.SaveProgress(ctx, other, 20*time.Second, 0) // a length the browser does not know
	must(t, err)
	started, err := s.ListStarted(ctx, 10)
	must(t, err)
	if !slices.Equal(ids(started), []int64{other, id}) {
		t.Errorf("started: %v", ids(started))
	}
	must(t, s.SetWatched(ctx, []int64{other}, false))
	if started, err = s.ListStarted(ctx, 10); err != nil || !slices.Equal(ids(started), []int64{id}) {
		t.Errorf("after marking by hand: %v, %v", ids(started), err)
	}
	_, err = s.SaveProgress(ctx, 999, time.Minute, time.Hour)
	wantErr(t, err, ErrNotFound)
	wantErr(t, s.SetWatched(ctx, []int64{id, 999}, true), ErrNotFound)
}

func TestNextEpisode(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	var episodes []int64
	for n := range 4 {
		episodes = append(episodes, addFiled(t, s, c, fmt.Sprint(n), kettle, 101+n, 100*time.Second))
	}
	next := func(why string, want int64) {
		t.Helper()
		c.now = c.now.Add(time.Minute)
		show, err := s.GetFiledShow(ctx, 1, kettle)
		must(t, err)
		if show.NextID != want {
			t.Errorf("%s: next is %d, not %d", why, show.NextID, want)
		}
	}
	next("nothing seen", episodes[0])
	must(t, s.SetWatched(ctx, episodes[1:2], true))
	next("began with the second", episodes[2])
	_, err := s.SaveProgress(ctx, episodes[0], 50*time.Second, 100*time.Second)
	must(t, err)
	next("half way through the first", episodes[0])
	c.now = c.now.Add(time.Minute)
	must(t, s.SetWatched(ctx, episodes[3:], true))
	next("the last is seen, so back to what is left", episodes[0])
	must(t, s.SetWatched(ctx, episodes, true))
	next("all seen", episodes[0])

	video, err := s.GetPlayable(ctx, episodes[2])
	must(t, err)
	if video.Next == nil || video.Next.ItemID != episodes[3] || video.ShowName != "Copper Kettle" {
		t.Errorf("after the third comes %+v of %q", video.Next, video.ShowName)
	}
	if video, err = s.GetPlayable(ctx, episodes[3]); err != nil || video.Next != nil {
		t.Errorf("after the last comes %+v, %v", video.Next, err)
	}
	_, err = s.GetFiledShow(ctx, 1, "other")
	wantErr(t, err, ErrNotFound)
	_, err = s.GetPlayable(ctx, addItem(t, s, "wanted", boxingDay).ID)
	wantErr(t, err, ErrNotFound)
}

// Specials are season 0, which sorts first but must be chosen last.
func TestSpecialsComeLast(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	special := addFiled(t, s, c, "special", kettle, 1, 100*time.Second)
	one := addFiled(t, s, c, "one", kettle, 101, 100*time.Second)
	two := addFiled(t, s, c, "two", kettle, 102, 100*time.Second)
	_, err := s.db.ExecContext(ctx, "UPDATE item SET season = 0 WHERE id = ?", special)
	must(t, err)
	next := func(why string, want int64) {
		t.Helper()
		c.now = c.now.Add(time.Minute)
		show, err := s.GetFiledShow(ctx, 1, kettle)
		must(t, err)
		if show.NextID != want {
			t.Errorf("%s: next is %d, not %d", why, show.NextID, want)
		}
	}
	next("nothing seen", one)
	must(t, s.SetWatched(ctx, []int64{two}, true))
	next("the last is seen, but not the first", one)
	must(t, s.SetWatched(ctx, []int64{two}, false))
	must(t, s.SetWatched(ctx, []int64{one}, true))
	c.now = c.now.Add(time.Minute)
	must(t, s.SetWatched(ctx, []int64{special}, true))
	next("a special in between", two)
	must(t, s.SetWatched(ctx, []int64{two}, true))
	next("all seen", one)
	must(t, s.SetWatched(ctx, []int64{special}, false))
	next("only the special is left", special)
	must(t, s.SetWatched(ctx, []int64{two}, false))
	_, err = s.SaveProgress(ctx, special, 50*time.Second, 100*time.Second)
	must(t, err)
	next("half way through the special", special)
	for _, id := range []int64{special, two} { // neither leads into the other's order
		if video, err := s.GetPlayable(ctx, id); err != nil || video.Next != nil {
			t.Errorf("after %d comes %+v, %v", id, video.Next, err)
		}
	}
}

// A mark on a video that is not on disk would keep it from being deleted.
func TestOnlyVideosOnDiskAreWatched(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	wanted := addItem(t, s, "wanted", boxingDay).ID
	_, err := s.SaveProgress(ctx, wanted, time.Minute, time.Hour)
	wantErr(t, err, ErrNotFound)
	wantErr(t, s.SetWatched(ctx, []int64{wanted}, true), ErrNotFound)

	filed := addFiled(t, s, c, "filed", "", 0, time.Hour)
	must(t, s.SetWatched(ctx, []int64{filed}, true))
	_, err = s.db.ExecContext(ctx, "DELETE FROM file WHERE item_id = ?", filed)
	must(t, err)
	_, err = s.db.ExecContext(ctx, "DELETE FROM item WHERE id = ?", filed)
	must(t, err)
	var left int
	must(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM watch").Scan(&left))
	if left != 0 {
		t.Errorf("%d marks are left of a video that is gone", left)
	}
}

func TestShowTitle(t *testing.T) {
	for _, test := range []struct{ key, folder, channel, want string }{
		{"youtube:channel:UCxxxx", "Old Name [UCxxxx]", "New Name", "New Name"},
		{"youtube:playlist:PLxxxx", "A [1] List [PLxxxx]", "Someone", "A [1] List"},
		{"youtube:playlist:PLxxxx", "Plain", "Someone", "Plain"},
	} {
		if got := showTitle(test.key, test.folder, test.channel); got != test.want {
			t.Errorf("%s is called %q, not %q", test.folder, got, test.want)
		}
	}
}

// TestBrowsingManyVideos holds the promise that the Watch page is quick with 5,000 videos. Each has a
// description as long as many real ones, which browsing must not read.
func TestBrowsingManyVideos(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	_, err := s.db.ExecContext(ctx, `INSERT INTO show_folder (library_id, series_key, folder, folder_key)
		WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 39)
		SELECT 1, 'youtube:channel:' || i, 'Show ' || i, 'show ' || i FROM n`)
	must(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO item (extractor, video_id, title, channel, published_at, live_status, media_json, state, library_id, route_reason, series_key, season, episode, created_at, updated_at)
		WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 4999)
		SELECT 'youtube', i, 'Video ' || i, 'Channel', i, '', json_object('Duration', 60000000000 + i, 'Description', hex(zeroblob(2000))), 'have', 1, '',
			IIF(i % 2, 'youtube:channel:' || (i % 40), NULL), IIF(i % 2, 2026, NULL), IIF(i % 2, i, NULL), i, i FROM n`)
	must(t, err)

	var plan string
	rows, err := s.db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+onDisk)
	must(t, err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, parent, unused int
		var step string
		must(t, rows.Scan(&id, &parent, &unused, &step))
		plan += step + "\n"
	}
	must(t, rows.Err())
	if want := "USING COVERING INDEX item_browse"; !strings.Contains(plan, want) {
		t.Errorf("browsing reads whole videos:\n%s", plan)
	}
	begun := time.Now()
	cards, total, err := s.ListCards(ctx, CardQuery{Limit: 48})
	must(t, err)
	if took := time.Since(begun); took > time.Second { // about 20 ms without the race detector
		t.Errorf("one page took %v", took)
	} else {
		t.Logf("one page took %v", took)
	}
	begun = time.Now()
	groups, err := s.Groups(ctx, 0)
	must(t, err)
	if time.Since(begun) > time.Second || groups.Ungrouped.Count != total || groups.Ungrouped.Unwatched != 5000 {
		t.Errorf("group counts took %v: %+v", time.Since(begun), groups)
	}
	if len(cards) != 48 || total != 2500+20 {
		t.Errorf("%d cards of %d", len(cards), total)
	}
}

// A subscription leads to the show its videos were filed as, and not to that of another one.
func TestShowPlaces(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	channel, tally := addShow(t, s, films, true, listed("one", "two"))
	list := model.Listing{Extractor: "youtubetab", ID: "PL1", Title: "Best of", Source: model.SourcePlaylist}
	playlist, _ := addShow(t, s, list, true, listed("one", "two"))
	if places, err := s.ShowPlaces(ctx); err != nil || len(places) != 0 {
		t.Errorf("before anything is filed: %v, %v", places, err)
	}
	for i, id := range tally.Added {
		c.now = c.now.Add(time.Minute)
		library := i + 1 // the subscription changed to another library in between
		_, err := s.db.ExecContext(ctx, "INSERT INTO show_folder (library_id, series_key, folder, folder_key) VALUES (?, ?, 'Films', 'films')", library, kettle)
		must(t, err)
		_, err = s.db.ExecContext(ctx, "UPDATE item SET state = 'have', library_id = ?, series_key = ?, season = 2026, episode = ?, updated_at = ? WHERE id = ?",
			library, kettle, id, c.now.UnixMilli(), id)
		must(t, err)
	}
	places, err := s.ShowPlaces(ctx)
	must(t, err)
	if want := (ShowPlace{LibraryID: 2, SeriesKey: kettle}); places[channel.ID] != want || len(places) != 1 {
		t.Errorf("places are %v, want %v for %d only (not %d)", places, want, channel.ID, playlist.ID)
	}
	show, err := s.GetFiledShow(ctx, places[channel.ID].LibraryID, places[channel.ID].SeriesKey)
	if err != nil || len(show.Episodes) != 1 {
		t.Errorf("the show is %+v, %v", show, err)
	}
}

// step2 is what a server in use has after version 2, with a subscription: a filed episode, one that waits,
// and an entry nobody chose.
const step2 = `
	INSERT INTO show (id, extractor, source_id, source, url, site, title, channel, channel_id, thumbnail, library_id, subscribed, paused, problem, created_at)
		VALUES (7, 'youtubetab', 'UCfilms', 'channel', 'https://youtube.com/@films', 'youtube.com', 'Films', 'Films', 'UCfilms', '', 1, 1, 0, '', 1);
	INSERT INTO show_folder (library_id, series_key, folder, folder_key) VALUES (1, 'youtube:channel:UCfilms', 'Films', 'films');
	INSERT INTO show_entry VALUES (7, 'youtube one', 1), (7, 'youtube three', 3), (7, 'youtube old', NULL);
	UPDATE item SET show_id = 7, media_json = '{"Extractor":"youtube","ID":"one","Title":"One","Duration":90000000000}' WHERE id = 1;
	UPDATE item SET show_id = 7, detailed = 0 WHERE id = 3;
	PRAGMA user_version = 2;`

func TestMigrationKeepsShows(t *testing.T) {
	ctx, path := t.Context(), filepath.Join(t.TempDir(), "dlish.db")
	db, err := sql.Open("sqlite", path)
	must(t, err)
	for _, step := range [][2]string{{"0001_init.sql", step1}, {"0002_shows.sql", step2}} {
		schema, err := migrationFiles.ReadFile("migrations/" + step[0])
		must(t, err)
		_, err = db.Exec(string(schema) + step[1])
		must(t, err)
	}
	must(t, db.Close())

	s, err := Open(ctx, path, "/media")
	must(t, err)
	defer func() { must(t, s.Close()) }()
	places, err := s.ShowPlaces(ctx)
	must(t, err)
	show, err := s.GetFiledShow(ctx, places[7].LibraryID, places[7].SeriesKey)
	must(t, err)
	if show.Title != "Films" || len(show.Episodes) != 1 || show.Episodes[0].Duration != 90*time.Second {
		t.Errorf("the show is %+v", show)
	}
	must(t, s.SetWatched(ctx, []int64{1}, true))
	if seen, err := s.SeenEntries(ctx, 7); err != nil || len(seen) != 3 {
		t.Errorf("entries: %v, %v", seen, err)
	}
	totals, err := s.TotalsByShow(ctx)
	if err != nil || totals[7].Items != 1 || totals[7].Waiting != 1 {
		t.Errorf("totals: %+v, %v", totals[7], err)
	}
}
