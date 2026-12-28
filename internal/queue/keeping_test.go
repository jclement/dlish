package queue

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// again asks for a video that dlish knows.
func (w *world) again(link string) store.Item {
	w.t.Helper()
	probe, err := w.queue.Probe(w.t.Context(), link)
	w.must(err)
	item, err := w.queue.Add(w.t.Context(), *probe.Media, store.Route{LibraryID: w.library.ID, Reason: "test"}, 0, true)
	w.must(err)
	return item
}

// keep changes what a subscription keeps and leaves out.
func (w *world) keep(show store.Show, keep store.Keep, skip model.Skip) {
	w.t.Helper()
	w.must(w.store.ChangeSubscription(w.t.Context(), show.ID, func(now *store.Show) error {
		now.Keep, now.Skip = keep, skip
		return nil
	}))
	w.queue.Tidy()
}

func (w *world) untilTree(files int) {
	w.t.Helper()
	w.until("the files to go", func() bool { return len(w.tree()) == files })
}

func (w *world) isKnown(show store.Show, id string) bool {
	return slices.Contains(slices.Concat(w.ids(show, model.ItemWanted), w.ids(show, model.ItemHave)), id)
}

func TestDelete(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	link := w.fake.Video("example.test", "one", nil)
	item := w.add(link)
	w.untilJob(item, model.JobDone)

	marker := filepath.Join(w.library.Path, filing.MarkerName)
	content, err := os.ReadFile(marker)
	w.must(err)
	w.must(os.Remove(marker))
	tree := w.tree()
	if _, err := w.queue.Delete(t.Context(), item.ID); !isKnown(err) || !strings.Contains(err.Error(), "Nothing was deleted") {
		t.Errorf("with the disk away: %v", err)
	}
	if got, err := w.store.GetItem(t.Context(), item.ID); err != nil || got.State != model.ItemHave || !slices.Equal(w.tree(), tree) {
		t.Errorf("with the disk away: %s, %q", got.State, w.tree())
	}
	w.must(os.WriteFile(marker, content, 0o644))

	mine := filepath.Join(w.library.Path, filepath.Dir(tree[0]), "my notes.txt")
	w.must(os.WriteFile(mine, []byte("mine"), 0o644))
	deleted, err := w.queue.Delete(t.Context(), item.ID)
	if err != nil || len(deleted.Left) != 0 || deleted.Problem != "" {
		t.Errorf("deleted: %+v, %v", deleted, err)
	}
	if left := w.tree(); len(left) != 1 || filepath.Base(left[0]) != "my notes.txt" {
		t.Errorf("on disk: %q", left)
	}
	if _, err := w.queue.Delete(t.Context(), item.ID); !isKnown(err) {
		t.Errorf("again: %v", err)
	}
	finds := func(want int) {
		t.Helper()
		if found, err := w.store.Search(t.Context(), item.Media.Title); err != nil || len(found.Videos) != want {
			t.Errorf("the search finds %+v, %v; want %d", found.Videos, err, want)
		}
	}
	finds(0)
	w.must(os.Remove(mine))

	probe, err := w.queue.Probe(t.Context(), link)
	w.must(err)
	if _, err := w.queue.Add(t.Context(), *probe.Media, store.Route{LibraryID: w.library.ID}, 0, false); !isKnown(err) {
		t.Errorf("a deleted video came back unasked: %v", err)
	}
	w.untilJob(w.again(link), model.JobDone)
	w.wantFiled(item)
	finds(1)
}

func TestDeleteLeavesAChangedFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	tree := w.tree()
	video := tree[slices.IndexFunc(tree, func(name string) bool { return strings.HasSuffix(name, ".mkv") })]
	w.must(os.WriteFile(filepath.Join(w.library.Path, video), []byte("a better copy from somewhere else"), 0o644))
	deleted, err := w.queue.Delete(t.Context(), item.ID)
	if err != nil || len(deleted.Left) != 1 || deleted.Left[0] != filepath.Join(w.library.Path, video) || len(w.tree()) != 1 {
		t.Errorf("%+v, %v; on disk %q", deleted, err, w.tree())
	}
}

// dlish can stop between noting that a video is deleted and deleting its files.
func TestInterruptedDelete(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	gone, back := w.add(w.fake.Video("example.test", "gone", nil)), w.add(w.fake.Video("example.test", "back", nil))
	w.untilJob(gone, model.JobDone)
	w.untilJob(back, model.JobDone)
	w.must(w.stop())
	w.open(w.dir)
	w.must(w.store.DeleteItem(t.Context(), gone.ID))
	w.must(w.store.DeleteItem(t.Context(), back.ID))
	w.again("https://example.test/back")                                 // someone changed their mind, so its files must stay
	if _, err := w.queue.removeFiles(t.Context(), back.ID); err != nil { // as if it was next in line
		t.Error(err)
	}
	w.queue.tidy(t.Context(), true)
	if tree := w.tree(); len(tree) == 0 || slices.ContainsFunc(tree, func(name string) bool { return !strings.Contains(name, "back") }) {
		t.Errorf("on disk: %q", tree)
	}
	w.start()
	w.untilJob(back, model.JobDone)
	w.wantFiled(back)
	// They were dlish's before, so they still are.
	if deleted, err := w.queue.Delete(t.Context(), back.ID); err != nil || len(deleted.Left) != 0 || len(w.tree()) != 0 {
		t.Errorf("%+v, %v; on disk %q", deleted, err, w.tree())
	}
}

func TestKeepsTheLast(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	now := time.Now()
	var links []any
	for i, name := range []string{"a", "b", "c", "d"} {
		links = append(links, w.filmsVideo(name, now.AddDate(0, 0, -1-i)))
	}
	show, _ := w.addShow(w.films(links...), Pick{What: PickAll}, true)
	w.keep(show, store.Keep{Last: 2, Unwatched: true}, model.Skip{})
	w.start()
	w.untilHave(show, "a", "b")
	w.until("the older ones to be left out", func() bool { return !w.isKnown(show, "c") && !w.isKnown(show, "d") })
	if w.fake.Count("download") != 2 {
		t.Errorf("downloaded what goes at once; yt-dlp ran %q", w.fake.Log())
	}
	files := len(w.tree())

	w.films(append([]any{w.filmsVideo("new", now)}, links...)...)
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.untilHave(show, "a", "new")
	w.untilTree(files)
	if got := w.ids(show, model.ItemDeleted); !slices.Equal(got, []string{"b"}) {
		t.Errorf("deleted %v", got)
	}
	// Neither a check nor a person asking for everything once more fetches what went.
	w.films(append([]any{w.filmsVideo("new", now)}, links...)...)
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.until("the check to end", func() bool { return !w.queue.IsChecking(show.ID) })
	if w.fake.Count("download") != 3 {
		t.Errorf("yt-dlp ran %q", w.fake.Log())
	}
}

// What an unmounted disk holds is neither deleted nor marked so.
func TestKeepingWaitsForTheDisk(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	a, b := w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now().AddDate(0, 0, -1))
	show, _ := w.addShow(w.films(a, b), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	tree := w.tree()
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	content, err := os.ReadFile(marker)
	w.must(err)
	w.must(os.Remove(marker))
	w.keep(show, store.Keep{Last: 1, Unwatched: true}, model.Skip{})
	w.queue.tidy(t.Context(), true)
	if !slices.Equal(w.tree(), tree) || len(w.ids(show, model.ItemHave)) != 2 {
		t.Errorf("have %v, on disk %q", w.ids(show, model.ItemHave), w.tree())
	}
	w.must(os.WriteFile(marker, content, 0o644))
	w.queue.tidy(t.Context(), true)
	if len(w.tree()) != len(tree)/2 || !slices.Equal(w.ids(show, model.ItemHave), []string{"a"}) {
		t.Errorf("have %v, on disk %q", w.ids(show, model.ItemHave), w.tree())
	}
}

func TestSteadyClock(t *testing.T) {
	start := time.Now()
	clock := newSteadyClock(start)
	if clock.isSteady(start.Add(settleTime / 2)) {
		t.Error("steady too soon")
	}
	if !clock.isSteady(start.Add(settleTime)) {
		t.Error("not steady after an hour")
	}
	if agree(time.Hour, 366*24*time.Hour) || agree(time.Hour, -time.Hour) || !agree(time.Hour, time.Hour+time.Second) {
		t.Error("a corrected date is not noticed, or a second counts as one")
	}
}

// Some of what a subscription skips shows only on a video's own page.
func TestSkip(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	page := func(name string, extra map[string]any) string {
		extra["channel"], extra["channel_id"], extra["timestamp"] = "Films", filmsID, time.Now().Unix()
		return w.fake.Video("www.youtube.com", name, extra)
	}
	plain := page("plain", map[string]any{})
	links := []any{plain, page("short", map[string]any{"media_type": "short"}), page("replay", map[string]any{"live_status": "was_live"}),
		page("members", map[string]any{"availability": "subscriber_only"}), page("closed", map[string]any{}),
		page("long", map[string]any{"duration": 7200}), page("asked", map[string]any{"media_type": "short"})}
	w.fake.OnProbe("closed", `fail "Join this channel to get access to members-only content like this video"`)
	listed := map[string]any{"_type": "url", "ie_key": "Fake", "id": "trailer", "url": "https://www.youtube.com/trailer", "title": "Big Film: Trailer"}

	show, _ := w.addShow(w.films(append(links, listed)...), Pick{What: PickAll}, true)
	if !w.isKnown(show, "trailer") {
		t.Fatal("nothing is skipped by default")
	}
	w.add("https://www.youtube.com/asked")
	w.keep(show, store.Keep{}, model.Skip{Shorts: true, Replays: true, MembersOnly: true, Words: []string{"trailer"}, LongerThan: time.Hour})
	w.fake.Video("www.youtube.com", "trailer", map[string]any{"title": "Big Film: Trailer", "channel": "Films", "channel_id": filmsID})
	w.start()
	w.untilHave(show, "asked", "plain")
	w.until("the rest to be left out", func() bool { return len(w.ids(show, model.ItemWanted)) == 0 })
	if w.fake.Count("download") != 2 {
		t.Errorf("yt-dlp ran %q", w.fake.Log())
	}

	// A later listing says so itself, and what was left out does not count as new.
	lists := w.fake.Count("probe " + filmsID)
	another := map[string]any{"_type": "url", "ie_key": "Fake", "id": "another", "url": "https://www.youtube.com/another", "title": "TRAILER 2"}
	w.films(append(links, listed, another)...)
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.until("the check to end", func() bool { return !w.queue.IsChecking(show.ID) && w.fake.Count("probe "+filmsID) > lists })
	if w.isKnown(show, "another") || w.fake.Count("probe another") != 0 || w.fake.Count("probe short") != 1 {
		t.Errorf("yt-dlp ran %q", w.fake.Log())
	}
}

func TestCountWithSkip(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	listing := model.Listing{Source: model.SourceChannel, Site: "youtube.com", Entries: []model.ListingEntry{
		{Extractor: "youtube", ID: "a", IsShort: true, Duration: time.Minute}, {Extractor: "youtube", ID: "b", Duration: time.Hour},
		{Extractor: "youtube", ID: "c"}}}
	for name, test := range map[string]struct {
		pick Pick
		skip model.Skip
		want Count
	}{
		"nothing":                      {Pick{What: PickAll}, model.Skip{}, Count{New: 3}},
		"Shorts":                       {Pick{What: PickAll}, model.Skip{Shorts: true}, Count{New: 2, Skipped: 1}},
		"lengths may be wrong":         {Pick{What: PickAll}, model.Skip{LongerThan: time.Minute}, Count{New: 2, Skipped: 1, IsLimit: true}},
		"the newest 2 of what is left": {Pick{What: PickNewest, Newest: 2}, model.Skip{Shorts: true}, Count{New: 2}},
	} {
		if got, err := w.queue.CountPick(t.Context(), listing, test.pick, test.skip); err != nil || got != test.want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestArtwork(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	png := "\x89PNG\x0d\x0a\x1a\x0a and more"
	fetched := make(chan string, 9)
	w.queue.readPicture = func(_ context.Context, link string) ([]byte, error) {
		fetched <- link
		if strings.HasSuffix(link, "/banner") {
			return nil, errors.New("404")
		}
		return []byte(png), nil
	}
	a, b := w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now())
	link := w.fake.List("www.youtube.com", filmsID, []any{a, b}, map[string]any{"id": filmsID, "channel_id": filmsID, "channel": "Films",
		"thumbnails": []any{map[string]any{"id": "avatar_uncropped", "url": "https://i.test/avatar"}, map[string]any{"id": "banner_uncropped", "url": "https://i.test/banner"}}})
	show, tally := w.addShow(link, Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	close(fetched)
	asked := map[string]int{}
	for link := range fetched {
		asked[link]++
	}
	if asked["https://i.test/avatar"] != 1 || asked["https://i.test/banner"] == 0 {
		t.Errorf("fetched %v", asked)
	}
	posters := func() (found []string) {
		for _, name := range w.tree() {
			if strings.HasPrefix(filepath.Base(name), "poster.") || strings.HasPrefix(filepath.Base(name), "fanart.") {
				found = append(found, name)
			}
		}
		return found
	}
	if got := posters(); len(got) != 1 || filepath.Base(got[0]) != "poster.png" {
		t.Errorf("pictures: %q", got)
	}
	// It belongs to the show, so it outlives any one video.
	for _, id := range tally.Added {
		if deleted, err := w.queue.Delete(t.Context(), id); err != nil || len(deleted.Left) != 0 {
			t.Errorf("%+v, %v", deleted, err)
		}
	}
	if got := posters(); len(got) != 1 {
		t.Errorf("after deleting its videos: %q", w.tree())
	}
}

// Whichever picture cannot be had, the other one is filed with the very first video.
func TestOnePictureWithoutTheOther(t *testing.T) {
	t.Parallel()
	for missing, want := range map[string]string{"avatar": "fanart.png", "banner": "poster.png"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.noFeed()
			w.library.Layout = model.LayoutShow
			w.must(w.store.UpdateLibrary(t.Context(), w.library))
			w.queue.readPicture = func(_ context.Context, link string) ([]byte, error) {
				if strings.HasSuffix(link, "/"+missing) {
					return nil, errors.New("404")
				}
				return []byte("\x89PNG\x0d\x0a\x1a\x0a and more"), nil
			}
			show, _ := w.addShow(w.fake.List("www.youtube.com", filmsID, []any{w.filmsVideo("a", time.Now())}, map[string]any{"id": filmsID,
				"channel_id": filmsID, "channel": "Films", "thumbnails": []any{map[string]any{"id": "avatar_uncropped", "url": "https://i.test/avatar"},
					map[string]any{"id": "banner_uncropped", "url": "https://i.test/banner"}}}), Pick{What: PickAll}, true)
			w.start()
			w.untilHave(show, "a")
			w.must(w.stop())
			if !slices.ContainsFunc(w.tree(), func(name string) bool { return filepath.Base(name) == want }) {
				t.Errorf("no %s: %q", want, w.tree())
			}
		})
	}
}

// Without dates the listing's order is all there is, and its first video is the newest.
func TestKeepsTheNewestWithoutDates(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	undated := func(name string) string {
		return w.fake.Video("www.youtube.com", name, map[string]any{"timestamp": nil, "upload_date": nil, "channel": "Films", "channel_id": filmsID})
	}
	old := []any{undated("old1"), undated("old2")}
	show, _ := w.addShow(w.films(old...), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "old1", "old2")
	w.films(append([]any{undated("new1"), undated("new2")}, old...)...)
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.untilHave(show, "new1", "new2", "old1", "old2")
	w.keep(show, store.Keep{Last: 3, Unwatched: true}, model.Skip{})
	w.until("the oldest to go", func() bool { return len(w.ids(show, model.ItemDeleted)) > 0 })
	w.keep(show, store.Keep{Last: 2, Unwatched: true}, model.Skip{})
	w.untilHave(show, "new1", "new2")
}

func TestNewestFirst(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	youtube := model.Listing{Source: model.SourceChannel, Site: "youtube.com", ID: filmsID}
	for name, test := range map[string]struct {
		entries []model.ListingEntry
		want    string
	}{
		"nothing known":             {[]model.ListingEntry{{ID: "a"}, {ID: "b"}}, "a b"},
		"the newest first":          {[]model.ListingEntry{{ID: "a", PublishedAt: day(2)}, {ID: "b", PublishedAt: day(1)}}, "a b"},
		"the oldest first":          {[]model.ListingEntry{{ID: "a", PublishedAt: day(1)}, {ID: "b", PublishedAt: day(1)}, {ID: "c", PublishedAt: day(2)}}, "c b a"},
		"episodes count up":         {[]model.ListingEntry{{ID: "a", Season: 1, Episode: 9}, {ID: "b", Season: 2, Episode: 1}}, "b a"},
		"mixed":                     {[]model.ListingEntry{{ID: "a", PublishedAt: day(1)}, {ID: "b", PublishedAt: day(3)}, {ID: "c", PublishedAt: day(2)}}, ""},
		"numbers and dates at odds": {[]model.ListingEntry{{ID: "a", PublishedAt: day(1), Episode: 2}, {ID: "b", PublishedAt: day(3), Episode: 1}}, ""},
		"rough dates of one day": {[]model.ListingEntry{{ID: "a", PublishedAt: day(1), IsRough: true},
			{ID: "b", PublishedAt: day(1).Add(time.Minute), IsRough: true}}, "a b"},
		"a few dates that fall": {[]model.ListingEntry{{ID: "a", PublishedAt: day(2)}, {ID: "b"}, {ID: "c", PublishedAt: day(1)}}, "a b c"},
		"a few dates that rise": {[]model.ListingEntry{{ID: "a", PublishedAt: day(1)}, {ID: "b"}, {ID: "c", PublishedAt: day(2)}}, ""},
		"several lists":         {[]model.ListingEntry{{ID: "a", Tab: 1}, {ID: "b", Tab: 2}}, ""},
		"empty":                 {nil, ""},
	} {
		youtube.Entries = test.entries
		if got := strings.ReplaceAll(strings.Join(newestFirst(youtube), ""), " ", ""); got != strings.ReplaceAll(test.want, " ", "") {
			t.Errorf("%s: %s, want %s", name, got, test.want)
		}
	}
	elsewhere := model.Listing{Source: model.SourceChannel, Site: "example.test", Entries: []model.ListingEntry{{ID: "a"}, {ID: "b"}}}
	playlist := model.Listing{Source: model.SourcePlaylist, Site: "youtube.com", ID: "PL1", Entries: elsewhere.Entries}
	if newestFirst(elsewhere) != nil || newestFirst(playlist) != nil {
		t.Error("the order of an undated playlist or a channel elsewhere counts")
	}
	// A few dates or numbers can run one way by chance in a shuffled list.
	for name, test := range map[string]struct {
		entries []model.ListingEntry
		want    int
	}{
		"some dated":    {[]model.ListingEntry{{ID: "a", PublishedAt: day(2)}, {ID: "b"}, {ID: "c", PublishedAt: day(1)}}, 0},
		"some numbered": {[]model.ListingEntry{{ID: "a", Episode: 1}, {ID: "b"}, {ID: "c", Episode: 2}}, 0},
		"some numbered, all of one day": {[]model.ListingEntry{{ID: "a", PublishedAt: day(1), Episode: 1}, {ID: "b", PublishedAt: day(1)},
			{ID: "c", PublishedAt: day(1), Episode: 2}}, 0},
		"all numbered, some dated": {[]model.ListingEntry{{ID: "a", PublishedAt: day(1), Episode: 1}, {ID: "b", Episode: 2},
			{ID: "c", PublishedAt: day(2), Episode: 3}}, 3},
	} {
		playlist.Entries = test.entries
		if got := newestFirst(playlist); len(got) != test.want {
			t.Errorf("%s: %q", name, got)
		}
	}
}

// path returns the full path of the one file on disk that has both texts in its name.
func (w *world) path(name, extension string) string {
	w.t.Helper()
	for _, file := range w.tree() {
		if strings.Contains(file, name) && strings.HasSuffix(file, extension) {
			return filepath.Join(w.library.Path, file)
		}
	}
	w.t.Fatalf("no %s of %s in %q", extension, name, w.tree())
	return ""
}

// A video that a person changed, replaced or moved is passed over, with everything that belongs to it.
func TestKeepingPassesOverWhatSomeoneChanged(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(w *world, video string) error{
		"replaced": func(_ *world, video string) error { return os.WriteFile(video, []byte("a better copy"), 0o644) },
		"edited, of the same size": func(_ *world, video string) error {
			at := time.Now().Add(time.Hour)
			return os.Chtimes(video, at, at)
		},
		"moved": func(w *world, video string) error { return os.Rename(video, filepath.Join(w.dir, "elsewhere.mkv")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.noFeed()
			show, _ := w.addShow(w.films(w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now().AddDate(0, 0, -1)),
				w.filmsVideo("c", time.Now().AddDate(0, 0, -2))), Pick{What: PickAll}, true)
			w.start()
			w.untilHave(show, "a", "b", "c")
			w.must(w.stop())
			w.must(change(w, w.path("[b]", ".mkv")))
			before := len(w.tree())
			w.keep(show, store.Keep{Last: 1, Unwatched: true}, model.Skip{})
			if comes, _, err := w.queue.Excess(t.Context(), w.show(show.ID)); err != nil || len(comes) != 1 {
				t.Errorf("would delete %+v, %v", comes, err)
			}
			w.queue.tidy(t.Context(), true)
			if got := w.ids(show, model.ItemHave); !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("have %v", got)
			}
			if after := w.tree(); len(after) >= before || !slices.ContainsFunc(after, func(file string) bool {
				return strings.Contains(file, "[b]") && strings.HasSuffix(file, ".info.json")
			}) {
				t.Errorf("on disk: %q", after)
			}
		})
	}
}

// Another disk of dlish's can be where the right one was.
func TestDeleteFindsNothing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	for _, file := range files {
		from := filepath.Join(w.library.Path, file.Path)
		w.must(os.Rename(from, from+".away"))
	}
	doomed, err := w.queue.PreviewDelete(t.Context(), item.ID)
	if err != nil || slices.ContainsFunc(doomed, func(one Doomed) bool { return one.Fate != filing.FateGone }) {
		t.Errorf("preview %+v, %v", doomed, err)
	}
	if _, err := w.queue.Delete(t.Context(), item.ID); !isKnown(err) || err.Error() != NoneFound {
		t.Errorf("err = %v", err)
	}
	w.wantRecord(item.ID, model.ItemHave, len(files))
	// What can be done is to take it off the list, but not while one of its files is there.
	first := filepath.Join(w.library.Path, files[0].Path)
	w.must(os.Rename(first+".away", first))
	if err := w.queue.TakeOff(t.Context(), item.ID); !isKnown(err) {
		t.Errorf("taken off although a file is there: %v", err)
	}
	w.wantRecord(item.ID, model.ItemHave, len(files))
	w.must(os.Rename(first, first+".away"))
	w.must(w.queue.TakeOff(t.Context(), item.ID))
	w.wantRecord(item.ID, model.ItemMissing, len(files))
	if len(w.tree()) != len(files) {
		t.Errorf("on disk: %q", w.tree())
	}
}

func (w *world) wantRecord(id int64, state model.ItemState, files int) {
	w.t.Helper()
	kept, err := w.store.ListFiles(w.t.Context(), id)
	w.must(err)
	if got, err := w.store.GetItem(w.t.Context(), id); err != nil || got.State != state || len(kept) != files {
		w.t.Errorf("%s with %d files, %v; want %s with %d", got.State, len(kept), err, state, files)
	}
}

// Some shares show every time an hour off after a change to summer time.
func TestDeleteWhenEveryTimeMoved(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	for _, file := range files {
		path := filepath.Join(w.library.Path, file.Path)
		info, err := os.Stat(path)
		w.must(err)
		w.must(os.Chtimes(path, info.ModTime(), info.ModTime().Add(time.Hour)))
	}
	if _, err := w.queue.Delete(t.Context(), item.ID); !isKnown(err) || err.Error() != NoneOurs {
		t.Errorf("err = %v", err)
	}
	w.wantRecord(item.ID, model.ItemHave, len(files))
	if len(w.tree()) != len(files) {
		t.Errorf("on disk: %q", w.tree())
	}
}

// Files that cannot be deleted yet stay on record, so that the video's page can say so.
func TestDeleteThatFails(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("nothing stops root from deleting")
	}
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	folder := filepath.Dir(w.path("one", ".mkv"))
	w.must(os.Chmod(folder, 0o555))
	defer func() { _ = os.Chmod(folder, 0o755) }()
	if deleted, err := w.queue.Delete(t.Context(), item.ID); err != nil || deleted.Problem == "" {
		t.Errorf("%+v, %v", deleted, err)
	}
	w.queue.tidy(t.Context(), true)
	if files, err := w.store.ListFiles(t.Context(), item.ID); err != nil || len(files) == 0 {
		t.Errorf("forgot files that are still there: %v, %v", files, err)
	}
	w.must(os.Chmod(folder, 0o755))
	w.queue.tidy(t.Context(), true)
	if files, err := w.store.ListFiles(t.Context(), item.ID); err != nil || len(files) != 0 || len(w.tree()) != 0 {
		t.Errorf("still %v on record, %q on disk, %v", files, w.tree(), err)
	}
}

// A folder that leads out of the library cannot be looked into, so nothing in it is marked as deleted.
func TestDeleteBehindALink(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.library.Layout = model.LayoutShow
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	folder := filepath.Dir(w.path("one", ".mkv"))
	outside := filepath.Join(w.dir, "outside")
	w.must(os.Rename(folder, outside))
	w.must(os.Symlink(outside, folder))
	if _, err := w.queue.Delete(t.Context(), item.ID); !isKnown(err) || !strings.Contains(err.Error(), "Nothing was deleted") {
		t.Errorf("err = %v", err)
	}
	if got, err := w.store.GetItem(t.Context(), item.ID); err != nil || got.State != model.ItemHave {
		t.Errorf("%s, %v", got.State, err)
	}
}

// Without the word to delete unwatched videos, older ones that wait are fetched all the same.
func TestRoomForUnwatched(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	now := time.Now()
	show, _ := w.addShow(w.films(w.filmsVideo("a", now), w.filmsVideo("b", now.AddDate(0, 0, -1)), w.filmsVideo("c", now.AddDate(0, 0, -2))),
		Pick{What: PickAll}, true)
	w.keep(show, store.Keep{Last: 1}, model.Skip{})
	w.start()
	w.untilHave(show, "a", "b", "c")
}

// A members-only video that opens up is fetched after all.
func TestMembersOnlyVideoOpens(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	closed := w.fake.Video("www.youtube.com", "early", map[string]any{"channel": "Films", "channel_id": filmsID, "timestamp": time.Now().Unix(),
		"availability": "subscriber_only"})
	probe, err := w.queue.Probe(t.Context(), w.films(w.filmsVideo("a", time.Now()), closed))
	w.must(err)
	show, _, err := w.queue.AddShow(t.Context(), NewShow{Listing: *probe.Listing, Pick: Pick{What: PickAll}, Subscribe: true,
		Route: store.Route{LibraryID: w.library.ID}, Skip: model.Skip{MembersOnly: true}})
	w.must(err)
	w.start()
	w.untilHave(show, "a")
	membersLeftOut := func() int {
		totals, err := w.store.TotalsByShow(t.Context())
		w.must(err)
		return totals[show.ID].LeftOut[store.LeftOutMembers]
	}
	w.until("it to be left out", func() bool { return membersLeftOut() == 1 })

	w.filmsVideo("early", time.Now())
	tally, err := w.store.RecordCheck(t.Context(), show.ID, store.Check{Next: time.Now().Add(time.Hour)}, subscriptionRoute)
	if err != nil || len(tally.Added) != 0 {
		t.Errorf("asked again at once: %+v, %v", tally, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(w.dir, "dlish.db"))
	w.must(err)
	defer func() { _ = db.Close() }()
	_, err = db.Exec("PRAGMA busy_timeout = 5000; UPDATE show_entry SET look_at = 1 WHERE look_at IS NOT NULL")
	w.must(err)
	_, err = w.store.RecordCheck(t.Context(), show.ID, store.Check{Next: time.Now().Add(time.Hour)}, subscriptionRoute)
	w.must(err)
	w.queue.Wake()
	w.untilHave(show, "a", "early")
	if membersLeftOut() != 0 {
		t.Error("it still counts as left out")
	}
}
