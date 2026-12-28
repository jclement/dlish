package queue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/feed"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const filmsID = "UCaaaaaaaaaaaaaaaaaaaaaa"

// filmsVideo adds a video of the test channel. Its date is what its own page says.
func (w *world) filmsVideo(name string, published time.Time) string {
	return w.fake.Video("www.youtube.com", name, map[string]any{"timestamp": published.Unix(), "channel": "Films", "channel_id": filmsID})
}

// films makes the test channel list these videos.
func (w *world) films(entries ...any) string {
	return w.fake.List("www.youtube.com", filmsID, entries, map[string]any{
		"id": filmsID, "channel_id": filmsID, "channel": "Films", "title": "Films - Videos"})
}

// addShow looks a list up and adds it.
func (w *world) addShow(link string, pick Pick, subscribe bool) (store.Show, store.Tally) {
	w.t.Helper()
	probe, err := w.queue.Probe(w.t.Context(), link)
	w.must(err)
	show, tally, err := w.queue.AddShow(w.t.Context(), NewShow{Listing: *probe.Listing, Pick: pick, Subscribe: subscribe,
		Route: store.Route{LibraryID: w.library.ID, Reason: "test"}})
	w.must(err)
	return show, tally
}

func (w *world) show(id int64) store.Show {
	w.t.Helper()
	show, err := w.store.GetShow(w.t.Context(), id)
	w.must(err)
	return show
}

// ids returns the site's IDs of a show's items in a state, sorted.
func (w *world) ids(show store.Show, state model.ItemState) []string {
	w.t.Helper()
	items, err := w.store.ListItems(w.t.Context(), store.ItemQuery{ShowID: show.ID, Limit: 100})
	w.must(err)
	ids := []string{}
	for _, item := range items {
		if item.State == state {
			ids = append(ids, item.Media.ID)
		}
	}
	slices.Sort(ids)
	return ids
}

func (w *world) untilHave(show store.Show, ids ...string) {
	w.t.Helper()
	w.until("the show to have "+strings.Join(ids, ", "), func() bool { return slices.Equal(w.ids(show, model.ItemHave), ids) })
}

// noFeed makes the feed fail, so that checks read the listing.
func (w *world) noFeed() {
	w.queue.readFeed = func(context.Context, string) ([]model.ListingEntry, error) { return nil, errors.New("404") }
}

func TestPick(t *testing.T) {
	day := func(n int) time.Time { return time.Date(2026, 12, n, 0, 0, 0, 0, time.UTC) }
	channel := model.Listing{Source: model.SourceChannel, Site: "youtube.com", Entries: []model.ListingEntry{
		{ID: "undated"}, {ID: "third", PublishedAt: day(3)}, {ID: "rough", PublishedAt: day(9), IsRough: true}, {ID: "tenth", PublishedAt: day(10)}}}
	playlist := channel
	playlist.Source = model.SourcePlaylist
	for name, test := range map[string]struct {
		listing model.Listing
		pick    Pick
		want    string
	}{
		"all, newest first":         {channel, Pick{What: PickAll}, "tenth rough third undated"},
		"all, in the list's order":  {playlist, Pick{What: PickAll}, "undated third rough tenth"},
		"newest":                    {channel, Pick{What: PickNewest, Newest: 2}, "tenth rough"},
		"newest of a playlist":      {playlist, Pick{What: PickNewest, Newest: 2}, "rough tenth"},
		"more than there are":       {channel, Pick{What: PickNewest, Newest: 9}, "tenth rough third undated"},
		"since, doubt counts as in": {channel, Pick{What: PickSince, Since: day(10)}, "tenth rough undated"},
		"chosen":                    {channel, Pick{What: PickChosen, Chosen: []int{1, 0}}, "third undated"},
		"none":                      {channel, Pick{What: PickNone}, ""},
	} {
		var got []string
		all := test.pick.apply(test.listing, model.Skip{})
		for _, entry := range all {
			if entry.Wanted {
				got = append(got, entry.ID)
			}
		}
		if strings.Join(got, " ") != test.want || len(all) != 4 {
			t.Errorf("%s: %v of %d, want %s", name, got, len(all), test.want)
		}
	}
	for _, bad := range []Pick{{}, {What: "some"}, {What: PickNone}, {What: PickNewest}, {What: PickSince}, {What: PickChosen},
		{What: PickChosen, Chosen: []int{4}}, {What: PickChosen, Chosen: []int{-1}}} {
		var refusal *Refusal
		if err := bad.Check(4, false); !errors.As(err, &refusal) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestDownloadOnce(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	now := time.Now()
	a, b := w.filmsVideo("a", now.AddDate(0, 0, -1)), w.filmsVideo("b", now.AddDate(0, 0, -2))
	old := w.filmsVideo("old", now.AddDate(-1, 0, 0))
	// "broken" has no page, and must not stop the others.
	show, tally := w.addShow(w.films(a, "https://www.youtube.com/broken", old, b), Pick{What: PickSince, Since: now.AddDate(0, 0, -7)}, false)
	if len(tally.Added) != 4 || w.fake.Count("probe") != 1 {
		t.Errorf("tally %+v; yt-dlp ran %q", tally, w.fake.Log())
	}
	w.start()
	w.untilHave(show, "a", "b")
	w.until("the old video to be left out", func() bool { return len(w.ids(show, model.ItemWanted)) == 1 })
	if w.fake.Count("download old") != 0 {
		t.Error("downloaded a video older than asked for")
	}
	items, err := w.store.ListItems(t.Context(), store.ItemQuery{ShowID: show.ID, Limit: 10})
	w.must(err)
	for _, item := range items {
		if item.Media.ID == "a" && (!item.Detailed || item.Media.Channel != "Films" || item.Media.PublishedAt.IsZero()) {
			t.Errorf("details are missing: %+v", item)
		}
	}
	if due, err := w.store.DueShows(t.Context(), longestWait); err != nil || len(due) != 0 || show.Subscribed {
		t.Errorf("a single download is checked again: %+v, %v", due, err)
	}
}

// A listing may call a video something else than its own page does.
func TestKnownByAnotherName(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	item := w.add(w.fake.Video("example.test", "real", nil))
	w.fake.Video("example.test", "alias", map[string]any{"id": "real"})
	link := w.fake.List("example.test", "list", []any{"https://example.test/alias"}, nil)
	show, _ := w.addShow(link, Pick{What: PickAll}, false)
	w.start()
	w.untilHave(show, "real")
	if _, tally := w.addShow(link, Pick{What: PickAll}, false); tally.Have != 1 || len(tally.Added) != 0 {
		t.Errorf("again: %+v", tally)
	}
	w.wantFiled(item)
	if got := w.fake.Count("download"); got != 1 {
		t.Errorf("downloaded %d times", got)
	}
}

func TestSubscriptionFindsNewVideos(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	now := time.Now()
	old, fresh := w.filmsVideo("old", now.AddDate(0, -3, 0)), w.filmsVideo("fresh", now)
	show, tally := w.addShow(w.films(old), Pick{What: PickNone}, true)
	if len(tally.Added) != 0 || !show.Subscribed || !show.NextCheckAt.After(now) {
		t.Errorf("subscribing: %+v, %+v", show, tally)
	}
	w.start()
	// "older" was cut off the first listing. That does not make it new.
	w.films(fresh, old, map[string]any{"_type": "url", "ie_key": "Fake", "id": "older", "url": "https://www.youtube.com/older",
		"timestamp": now.AddDate(0, -4, 0).Unix()})
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.untilHave(show, "fresh")
	if got := w.show(show.ID); got.Problem != "" || got.ListedAt.IsZero() || !got.NextCheckAt.After(now) {
		t.Errorf("after the check: %+v", got)
	}
	if w.fake.Count("download") != 1 || w.fake.Count("probe older") != 0 {
		t.Errorf("yt-dlp ran %q", w.fake.Log())
	}
}

// Whatever a site answers, nothing is lost and nothing old comes back as new.
func TestCheckThatGoesWrong(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		change  func(w *world)
		problem string // part of it; empty if the check counts as fine
		pauses  bool
	}{
		"empty": {func(w *world) { w.films() }, "listed no videos", false},
		"short": {func(w *world) { w.films("https://www.youtube.com/a") }, "", false},
		"another list": {func(w *world) {
			w.fake.List("www.youtube.com", filmsID, []any{"https://www.youtube.com/x"}, map[string]any{"id": "PLx"})
		}, "no longer leads", false},
		"a video":       {func(w *world) { w.fake.Video("www.youtube.com", filmsID, nil) }, "no longer leads", false},
		"site down":     {func(w *world) { w.fake.OnProbe(filmsID, "fail 'HTTP Error 503: Service Unavailable'") }, "had a problem", false},
		"rate limiting": {func(w *world) { w.fake.OnProbe(filmsID, "fail 'HTTP Error 429: Too Many Requests'") }, "limiting", true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.noFeed()
			a, b := w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now())
			show, _ := w.addShow(w.films(a, b), Pick{What: PickAll}, true)
			w.start()
			w.untilHave(show, "a", "b")
			tree := w.tree()

			test.change(w)
			lists := w.fake.Count("probe " + filmsID)
			w.must(w.queue.CheckNow(t.Context(), show.ID))
			w.until("the check to end", func() bool {
				return w.fake.Count("probe "+filmsID) > lists && !w.queue.IsChecking(show.ID) && w.show(show.ID).NextCheckAt.After(time.Now())
			})
			got := w.show(show.ID)
			if !strings.Contains(got.Problem, test.problem) || (got.Problem == "") != (test.problem == "") {
				t.Errorf("problem: %q", got.Problem)
			}
			pauses, err := w.store.SitePauses(t.Context())
			w.must(err)
			if len(pauses) == 1 != test.pauses {
				t.Errorf("pauses: %v", pauses)
			}
			if err := w.queue.CheckNow(t.Context(), show.ID); test.pauses != isKnown(err) {
				t.Errorf("checking again: %v", err)
			}
			if !slices.Equal(w.ids(show, model.ItemHave), []string{"a", "b"}) || !slices.Equal(w.tree(), tree) || w.fake.Count("download") != 2 {
				t.Errorf("have %v, on disk %q", w.ids(show, model.ItemHave), w.tree())
			}
		})
	}
}

func TestFeed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var answer atomic.Pointer[[]model.ListingEntry]
	w.queue.readFeed = func(_ context.Context, channel string) ([]model.ListingEntry, error) {
		if channel != filmsID {
			t.Errorf("asked for %q", channel)
		}
		return *answer.Load(), nil
	}
	entry := func(name string) model.ListingEntry {
		return model.ListingEntry{Extractor: "fake", ID: name, Title: name, URL: w.filmsVideo(name, time.Now()), PublishedAt: time.Now()}
	}
	old := entry("old")
	show, _ := w.addShow(w.films(old.URL), Pick{What: PickNone}, true)
	lists := w.fake.Count("probe " + filmsID)
	due := func() {
		show := w.show(show.ID)
		result, err := w.queue.look(t.Context(), show)
		w.must(err)
		_, err = w.store.RecordCheck(t.Context(), show.ID, result, subscriptionRoute)
		w.must(err)
	}

	answer.Store(&[]model.ListingEntry{entry("fresh"), old})
	due()
	if got := w.ids(show, model.ItemWanted); !slices.Equal(got, []string{"fresh"}) || w.fake.Count("probe "+filmsID) != lists {
		t.Errorf("wanted %v; yt-dlp ran %q", got, w.fake.Log())
	}
	// When nothing in a full feed is familiar, there may be more than it holds.
	full := make([]model.ListingEntry, feed.Size)
	for i := range full {
		full[i] = entry("n" + string(rune('a'+i)))
	}
	answer.Store(&full)
	due()
	if w.fake.Count("probe "+filmsID) != lists+1 {
		t.Errorf("did not read the listing; yt-dlp ran %q", w.fake.Log())
	}
}

// A quiet tab says nothing about a busy one, and a tab that is new to the channel is not news.
func TestBusyTabBesideAQuietOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	now := time.Now()
	entries := func(name string, count int, published time.Time) []any {
		list := make([]any, count)
		for i := range list {
			id := fmt.Sprintf("%s%02d", name, i)
			list[i] = map[string]any{"_type": "url", "ie_key": "Fake", "id": id, "url": "https://www.youtube.com/" + id, "timestamp": published.Unix()}
		}
		return list
	}
	tabs := func(lists ...[]any) []any {
		nested := make([]any, len(lists))
		for i, list := range lists {
			nested[i] = map[string]any{"_type": "playlist", "id": filmsID, "entries": list}
		}
		return nested
	}
	streams, videos := entries("stream", 3, now.AddDate(0, -1, 0)), entries("video", 80, now)
	shorts := entries("short", 60, now.AddDate(-2, 0, 0))
	show, _ := w.addShow(w.films(tabs(streams)...), Pick{What: PickNone}, true)

	w.films(tabs(videos, streams, shorts, nil)...)
	w.fake.List("www.youtube.com", "newest", tabs(videos[:newestListed], streams, shorts[:newestListed], nil), map[string]any{
		"id": filmsID, "channel_id": filmsID, "channel": "Films"})
	w.fake.OnProbe(filmsID, `case "$*" in *--playlist-end*) name=newest ;; esac`)
	show.ListedAt = time.Time{} // so that the listing is due
	result, err := w.queue.look(t.Context(), show)
	w.must(err)
	wanted := map[string]bool{}
	for _, entry := range result.Entries {
		if entry.Wanted {
			wanted[entry.ID] = true
		}
	}
	if len(result.Entries) != 140 || len(wanted) != 80 || !wanted["video79"] {
		t.Errorf("found %d, wants %d; yt-dlp ran %q", len(result.Entries), len(wanted), w.fake.Log())
	}
	_, err = w.store.RecordCheck(t.Context(), show.ID, result, subscriptionRoute)
	w.must(err)
	if lists := w.fake.Count("probe"); lists != 3 {
		t.Errorf("read %d listings", lists)
	}
	if result, err = w.queue.look(t.Context(), show); err != nil || len(result.Entries) != 0 || w.fake.Count("probe") != 4 {
		t.Errorf("found again: %d, %v; yt-dlp ran %q", len(result.Entries), err, w.fake.Log())
	}
}

// What the feed found counts, although the listing that was due as well failed.
func TestFeedCountsWhenTheListingFails(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	show, _ := w.addShow(w.films(w.filmsVideo("old", time.Now())), Pick{What: PickNone}, true)
	fresh := model.ListingEntry{Extractor: "fake", ID: "fresh", URL: w.filmsVideo("fresh", time.Now()), PublishedAt: time.Now()}
	w.queue.readFeed = func(context.Context, string) ([]model.ListingEntry, error) { return []model.ListingEntry{fresh}, nil }
	w.fake.OnProbe(filmsID, "fail 'HTTP Error 503: Service Unavailable'")
	show.ListedAt = time.Now().Add(-2 * safetyEvery)
	w.queue.checkShow(t.Context(), show)
	if got := w.show(show.ID); got.Problem == "" || !slices.Equal(w.ids(show, model.ItemWanted), []string{"fresh"}) {
		t.Errorf("problem %q, wanted %v", got.Problem, w.ids(show, model.ItemWanted))
	}
}

// An empty answer when subscribing must not make a whole playlist look new later.
func TestFirstListingAfterAnEmptyOne(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	a, b, c := w.fake.Video("example.test", "a", nil), w.fake.Video("example.test", "b", nil), w.fake.Video("example.test", "c", nil)
	show, _ := w.addShow(w.fake.List("example.test", "list", []any{}, nil), Pick{What: PickNone}, true)
	check := func() { w.queue.checkShow(t.Context(), w.show(show.ID)) }
	check() // still empty
	w.fake.List("example.test", "list", []any{a, b}, nil)
	check()
	if got := w.ids(show, model.ItemWanted); len(got) != 0 {
		t.Errorf("old videos count as new: %v", got)
	}
	w.fake.List("example.test", "list", []any{a, b, c}, nil)
	check()
	if got := w.ids(show, model.ItemWanted); !slices.Equal(got, []string{"c"}) {
		t.Errorf("wanted %v", got)
	}
}

// Someone who pastes a video's link wants that one, now, however old it is.
func TestPastedVideoOfAShowMovesUp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	now := time.Now()
	old := w.filmsVideo("old", now.AddDate(-1, 0, 0))
	show, tally := w.addShow(w.films(w.filmsVideo("a", now), old), Pick{What: PickSince, Since: now.AddDate(0, 0, -7)}, false)
	item := w.add(old)
	if item.ID != tally.Added[1] || !item.NotBefore.IsZero() || w.job(item).Priority != store.PriorityPasted {
		t.Errorf("after pasting: %+v, %+v", item, w.job(item))
	}
	w.start()
	w.untilHave(show, "a", "old")
	log := w.fake.Log()
	at := func(prefix string) int {
		return slices.IndexFunc(log, func(line string) bool { return strings.HasPrefix(line, prefix) })
	}
	if at("download old") > at("download a") {
		t.Errorf("the pasted one was not first; yt-dlp ran %q", log)
	}
}

// A site that wants a signed-in account is asked three times, not once for each video.
func TestSignInHoldsTheRestOfAShow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var links []any
	for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
		links = append(links, w.filmsVideo(name, time.Now()))
		w.fake.OnDownload(name, `[ -f "$D/open" ] || fail "Sign in to confirm your age"`)
	}
	show, _ := w.addShow(w.films(links...), Pick{What: PickAll}, false)
	w.start()
	w.until("the show to be held", func() bool { return w.show(show.ID).LoginSite == "youtube.com" })
	pasted := w.add(w.filmsVideo("pasted", time.Now())) // not held, and says nothing about the others
	w.untilJob(pasted, model.JobDone)
	stuck, err := w.store.ListJobs(t.Context(), -1, model.JobNeedsUser)
	w.must(err)
	waiting, err := w.store.CountWaiting(t.Context())
	w.must(err)
	if len(stuck) != refusalsToHold || len(waiting) != 1 || !waiting[0].IsHeld || waiting[0].Count != 3 {
		t.Errorf("%d stuck, waiting %+v; yt-dlp ran %q", len(stuck), waiting, w.fake.Log())
	}
	w.fake.Touch("open")
	w.must(w.queue.RetrySignIn(t.Context(), "www.youtube.com", false))
	w.untilHave(show, "a", "b", "c", "d", "e", "f")
}

// Age-restricted videos in one channel, or pasted, do not stop another channel at its first.
func TestRefusalsCountForOneShow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	refused := func(name string) string {
		w.fake.OnDownload(name, `fail "Sign in to confirm your age"`)
		return w.fake.Video("example.test", name, nil)
	}
	for _, name := range []string{"p1", "p2", "p3"} {
		w.add(refused(name))
	}
	first := w.fake.List("example.test", "first", []any{refused("a"), refused("b"), refused("c"), refused("d")}, nil)
	held, _ := w.addShow(first, Pick{What: PickAll}, false)
	second := w.fake.List("example.test", "second", []any{refused("x"), w.fake.Video("example.test", "y", nil)}, nil)
	healthy, _ := w.addShow(second, Pick{What: PickAll}, false)
	w.start()
	w.untilHave(healthy, "y")
	if w.show(healthy.ID).LoginSite != "" || w.show(held.ID).LoginSite == "" {
		t.Errorf("held: the healthy show for %q, the other for %q", w.show(healthy.ID).LoginSite, w.show(held.ID).LoginSite)
	}
}

func TestSuccessBetweenRefusals(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	var links []any
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		links = append(links, w.filmsVideo(name, time.Now()))
		if name != "c" {
			w.fake.OnDownload(name, `fail "Sign in to confirm your age"`)
		}
	}
	show, _ := w.addShow(w.films(links...), Pick{What: PickAll}, false)
	w.start()
	w.until("all to be tried", func() bool {
		stuck, err := w.store.ListJobs(t.Context(), -1, model.JobNeedsUser)
		return err == nil && len(stuck) == 4
	})
	if held := w.show(show.ID).LoginSite; held != "" {
		t.Errorf("held for %s, although not three in a row were refused", held)
	}
}

func TestMembersOnlyVideoIsNotedInItsShow(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.fake.OnDownload("a", `fail "Join this channel to get access"`)
	show, tally := w.addShow(w.films(w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now())), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "b")
	w.untilJob(store.Item{ID: tally.Added[0]}, model.JobNeedsUser)
	asks, err := w.store.NextJobs(t.Context(), 9, model.JobNeedsUser)
	w.must(err)
	totals, err := w.store.TotalsByShow(t.Context())
	w.must(err)
	if len(asks) != 0 || totals[show.ID].MembersOnly != 1 || totals[show.ID].Waiting != 0 {
		t.Errorf("asks for %d, totals %+v", len(asks), totals[show.ID])
	}
}

func TestRestartDuringACheck(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.noFeed()
	show, _ := w.addShow(w.films("https://www.youtube.com/a"), Pick{What: PickNone}, true)
	w.films(w.filmsVideo("b", time.Now()), "https://www.youtube.com/a")
	w.fake.OnProbe(filmsID, waitFor("go"))
	w.start()
	w.untilHealthy()
	w.must(w.queue.CheckNow(t.Context(), show.ID))
	w.until("the check to begin", func() bool { return w.queue.IsChecking(show.ID) && w.fake.Count("probe") == 2 })
	w.must(w.stop())
	if got := w.show(show.ID); got.Problem != "" || got.NextCheckAt.After(time.Now()) {
		t.Errorf("stopping counted as a failure: %+v", got)
	}
	w.fake.Touch("go")
	w.must(w.store.Close())
	w.open(w.dir)
	w.noFeed()
	w.start()
	w.untilHave(show, "b")
}

// A backfill waits behind a pasted link, and behind a site that wants calm.
func TestBackfillGivesWay(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	links := []any{w.filmsVideo("a", time.Now()), w.filmsVideo("b", time.Now()), w.filmsVideo("c", time.Now())}
	w.fake.OnDownload("a", `[ -f "$D/calm" ] || fail 'HTTP Error 429: Too Many Requests'`)
	show, tally := w.addShow(w.films(links...), Pick{What: PickAll}, false)
	pasted := w.add(w.filmsVideo("pasted", time.Now()))
	w.start()
	w.untilJob(pasted, model.JobDone)
	w.until("the site to be paused", func() bool { pauses, err := w.store.SitePauses(t.Context()); return err == nil && len(pauses) == 1 })
	var downloads []string
	for _, line := range w.fake.Log() {
		if strings.HasPrefix(line, "download") {
			downloads = append(downloads, strings.Fields(line)[1])
		}
	}
	if !slices.Equal(downloads, []string{"pasted", "a"}) {
		t.Errorf("downloaded %v", downloads)
	}
	w.fake.Touch("calm")
	w.must(w.queue.Retry(t.Context(), w.job(store.Item{ID: tally.Added[0]}).ID))
	w.untilHave(show, "a", "b", "c")
}

func TestPrivateVideoOfAShowIsTriedAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.filmsVideo("a", time.Now())
	w.fake.OnProbe("a", "fail 'Private video. Sign in if you have been granted access'")
	_, tally := w.addShow(w.films("https://www.youtube.com/a"), Pick{What: PickAll}, false)
	w.start()
	job := w.untilJob(store.Item{ID: tally.Added[0]}, model.JobWaiting)
	if wait := time.Until(job.RunAfter); job.ErrorClass != model.ErrUnavailable || wait < 6*24*time.Hour {
		t.Errorf("tries again in %s: %+v", wait, job)
	}
}
