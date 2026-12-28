package store

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var boxingDay = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// clock is a time that tests move by hand.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) read() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *clock) advance(by time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(by)
}

func openTest(t *testing.T) (*Store, *clock) {
	t.Helper()
	// The odd folder name proves that the path is escaped in the connection string.
	path := filepath.Join(t.TempDir(), "a folder?&%20#", "dlish.db")
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	s, err := Open(t.Context(), path, "/media")
	must(t, err)
	t.Cleanup(func() { must(t, s.Close()) })
	c := &clock{now: boxingDay}
	s.now = c.read
	return s, c
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantErr(t *testing.T, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Fatalf("got error %v, want %v", got, want)
	}
}

func addItem(t *testing.T, s *Store, id string, published time.Time) Item {
	t.Helper()
	item, created, err := s.AddItem(t.Context(), model.Media{Extractor: "youtube", ID: id, Title: "Video " + id, Site: "youtube.com",
		PublishedAt: published}, Route{LibraryID: 1, RuleID: 2, Reason: "Fits: it comes from a channel."})
	must(t, err)
	if !created {
		t.Fatalf("item %s already existed", id)
	}
	return item
}

func enqueue(t *testing.T, s *Store, itemID int64, site string) Job {
	t.Helper()
	job, created, err := s.EnqueueJob(t.Context(), NewJob{ItemID: itemID, Site: site})
	must(t, err)
	if !created {
		t.Fatal("job already existed")
	}
	return job
}

func TestFirstStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	for range 2 { // opening again must not seed again
		s, err := Open(t.Context(), path, "/media")
		must(t, err)
		libraries, err := s.ListLibraries(t.Context())
		must(t, err)
		var got []string
		for _, library := range libraries {
			got = append(got, library.Name+" "+library.Path+" "+string(library.Layout))
			if library.IsDefault != (library.Name == "Videos") {
				t.Errorf("%s: default = %v", library.Name, library.IsDefault)
			}
		}
		if want := []string{"Music /media/music music", "Shows /media/shows show", "Videos /media/videos video"}; !slices.Equal(got, want) {
			t.Errorf("libraries = %q", got)
		}
		rules, err := s.ListRules(t.Context())
		must(t, err)
		if len(rules) != 2 || !slices.Equal(rules[0].Match.Kinds, []model.Kind{model.KindAudio}) || len(rules[1].Match.Sources) != 2 {
			t.Errorf("rules = %+v", rules)
		}
		profiles, err := s.ListProfiles(t.Context())
		must(t, err)
		if len(profiles) != 3 {
			t.Errorf("profiles = %+v", profiles)
		}
		must(t, s.Close())
	}
	info, err := os.Stat(path)
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("database mode = %v", info.Mode())
	}
}

func TestConnectionSettings(t *testing.T) {
	s, _ := openTest(t)
	migrations, err := fs.Glob(migrationFiles, "migrations/*.sql")
	must(t, err)
	for pragma, want := range map[string]string{"journal_mode": "wal", "foreign_keys": "1", "synchronous": "2", "user_version": strconv.Itoa(len(migrations))} {
		var got string
		must(t, s.db.QueryRow("PRAGMA "+pragma).Scan(&got))
		if got != want {
			t.Errorf("%s = %s, want %s", pragma, got, want)
		}
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	s, err := Open(t.Context(), path, "/media")
	must(t, err)
	_, err = s.db.Exec("PRAGMA user_version = 999")
	must(t, err)
	must(t, s.Close())
	if s, err := Open(t.Context(), path, "/media"); err == nil {
		_ = s.Close()
		t.Fatal("opened a database from the future")
	}
}

func TestLibraries(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	kids, err := s.CreateLibrary(ctx, model.Library{Name: "Kids", Path: "/media/kids", Layout: model.LayoutShow, ProfileID: 1, IsDefault: true})
	must(t, err)
	kids.JellyfinPath = "/data/kids"
	must(t, s.UpdateLibrary(ctx, kids))
	got, err := s.GetLibrary(ctx, kids.ID)
	must(t, err)
	if got != kids || got.IsDefault {
		t.Errorf("got %+v, want %+v", got, kids)
	}
	_, err = s.CreateLibrary(ctx, model.Library{Name: "KIDS", Path: "/media/other", ProfileID: 1})
	wantErr(t, err, ErrDuplicate)
	if _, err = s.CreateLibrary(ctx, model.Library{Name: "Up", Path: "/media/../etc", ProfileID: 1}); err == nil {
		t.Error("accepted a path with ..")
	}

	must(t, s.SetDefaultLibrary(ctx, kids.ID))
	wantErr(t, s.DeleteLibrary(ctx, kids.ID), ErrDefaultLibrary)
	wantErr(t, s.SetDefaultLibrary(ctx, 999), ErrNotFound)
	if got, err = s.GetLibrary(ctx, kids.ID); err != nil || !got.IsDefault {
		t.Errorf("a failed change lost the default: %+v, %v", got, err)
	}
	wantErr(t, s.DeleteLibrary(ctx, 1), ErrInUse) // a rule points at Shows
	must(t, s.DeleteLibrary(ctx, 2))              // Videos, no longer the default

	item := addItem(t, s, "a", boxingDay)
	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: kids.ID}))
	must(t, s.SetDefaultLibrary(ctx, 1))
	wantErr(t, s.DeleteLibrary(ctx, kids.ID), ErrInUse)
	must(t, s.DeleteItem(ctx, item.ID))
	must(t, s.DeleteLibrary(ctx, kids.ID))
	if item, err = s.GetItem(ctx, item.ID); err != nil || item.State != model.ItemDeleted {
		t.Errorf("deleting a library lost a tombstone: %+v, %v", item, err)
	}
}

func TestProfiles(t *testing.T) {
	s, _ := openTest(t)
	profile, err := s.CreateProfile(t.Context(), model.Profile{Name: "Small", MaxHeight: 480, SubLangs: []string{"en", "fr"}, ExtraArgs: []string{"--limit-rate=1M"}})
	must(t, err)
	profile.SponsorBlock = true
	must(t, s.UpdateProfile(t.Context(), profile))
	got, err := s.GetProfile(t.Context(), profile.ID)
	must(t, err)
	if !reflect.DeepEqual(got, profile) {
		t.Errorf("got %+v, want %+v", got, profile)
	}
	must(t, s.DeleteProfile(t.Context(), profile.ID))
	wantErr(t, s.DeleteProfile(t.Context(), 1), ErrInUse)
}

func TestRules(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	match := model.Match{Channels: []model.NamedID{{ID: "UCx", Name: "Copper Kettle"}}, LongerThan: time.Hour}
	third, err := s.CreateRule(ctx, model.Rule{LibraryID: 2, Match: match})
	must(t, err)
	must(t, s.ReorderRules(ctx, []int64{third.ID, 2, 1}))
	rules, err := s.ListRules(ctx)
	must(t, err)
	if len(rules) != 3 || rules[0].ID != third.ID || rules[2].ID != 1 || !reflect.DeepEqual(rules[0].Match, match) {
		t.Errorf("rules = %+v", rules)
	}
	for _, ids := range [][]int64{{1, 2}, {1, 2, 2}, {1, 2, 99}, {1, 2, third.ID, third.ID}} {
		wantErr(t, s.ReorderRules(ctx, ids), ErrStale)
	}
	if after, _ := s.ListRules(ctx); !reflect.DeepEqual(after, rules) {
		t.Error("a refused reorder changed something")
	}
	third.LibraryID = 3
	must(t, s.UpdateRule(ctx, third))
	must(t, s.DeleteRule(ctx, third.ID))
	wantErr(t, s.DeleteRule(ctx, third.ID), ErrNotFound)
}

// ---- Items ----

func TestItemsAreUniqueAndTombstonesHold(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	item := addItem(t, s, "a", boxingDay)
	must(t, s.DeleteItem(ctx, item.ID))

	again, created, err := s.AddItem(ctx, model.Media{Extractor: "youtube", ID: "a", Title: "New title"}, Route{LibraryID: 2})
	must(t, err)
	if created || again.ID != item.ID || again.State != model.ItemDeleted || again.Media.Title != "Video a" {
		t.Errorf("a deleted video came back: %+v", again)
	}
	_, _, err = s.EnqueueJob(ctx, NewJob{ItemID: item.ID, Site: "youtube.com"})
	wantErr(t, err, ErrTombstone)
	must(t, s.MarkMissing(ctx, item.ID)) // must not turn deleted into missing
	if got, _ := s.GetItem(ctx, item.ID); got.State != model.ItemDeleted {
		t.Errorf("state = %s", got.State)
	}

	must(t, s.WantItem(ctx, item.ID, Route{LibraryID: 2, Reason: "You chose it."}))
	enqueue(t, s, item.ID, "youtube.com")
	wantErr(t, s.DeleteItem(ctx, item.ID), ErrJobOpen)

	_, err = s.FindItem(ctx, "vimeo", "a")
	wantErr(t, err, ErrNotFound)
	media := again.Media
	media.Title, media.LiveStatus = "Better title", model.LiveWas
	must(t, s.UpdateItemMedia(ctx, item.ID, media))
	media.ID = "b"
	wantErr(t, s.UpdateItemMedia(ctx, item.ID, media), ErrNotFound)
	got, err := s.FindItem(ctx, "youtube", "a")
	must(t, err)
	if got.Media.Title != "Better title" || !got.Media.PublishedAt.Equal(boxingDay) || got.Route.Reason != "You chose it." {
		t.Errorf("got %+v", got)
	}
}

func TestListItems(t *testing.T) {
	s, _ := openTest(t)
	for _, id := range []string{"a", "b", "c"} {
		addItem(t, s, id, boxingDay)
	}
	must(t, s.IgnoreItem(t.Context(), 2))
	page, err := s.ListItems(t.Context(), ItemQuery{States: []model.ItemState{model.ItemWanted, model.ItemHave}, LibraryID: 1, Limit: 1})
	must(t, err)
	if len(page) != 1 || page[0].Media.ID != "c" {
		t.Fatalf("first page = %+v", page)
	}
	page, err = s.ListItems(t.Context(), ItemQuery{States: []model.ItemState{model.ItemWanted}, BeforeID: page[0].ID})
	must(t, err)
	if len(page) != 1 || page[0].Media.ID != "a" {
		t.Fatalf("second page = %+v", page)
	}
}

// ---- Episodes ----

const kettle = "youtube:channel:UCxxxx"

func TestEpisodeNumbers(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	late := addItem(t, s, "late", boxingDay.Add(time.Hour))
	tieA := addItem(t, s, "tie a", boxingDay)
	tieB := addItem(t, s, "tie b", boxingDay)
	eastern := addItem(t, s, "eastern", time.Date(2026, 12, 31, 20, 0, 0, 0, time.FixedZone("", -5*3600))) // 2027 in UTC
	undated := addItem(t, s, "undated", time.Time{})                                                       // added at noon too

	items, err := s.AllocateEpisodes(ctx, kettle, false, []int64{late.ID, tieB.ID, tieA.ID, eastern.ID, undated.ID})
	must(t, err)
	want := [][2]int{{2026, 122604}, {2026, 122601}, {2026, 122602}, {2027, 10101}, {2026, 122603}}
	for i, item := range items {
		if got := [2]int{item.Season, item.Episode}; got != want[i] {
			t.Errorf("%s = %v, want %v", item.Media.ID, got, want[i])
		}
	}

	// An older video found later takes the next number, and nothing is renumbered.
	backfill := addItem(t, s, "backfill", boxingDay.Add(-time.Hour))
	season, episode, err := s.PreviewEpisode(ctx, kettle, false, model.Media{}, boxingDay)
	must(t, err)
	items, err = s.AllocateEpisodes(ctx, kettle, false, []int64{backfill.ID, late.ID})
	must(t, err)
	if items[0].Episode != 122605 || items[1].Episode != 122604 || season != 2026 || episode != 122605 {
		t.Errorf("backfill = %d, late = %d, preview = %d %d", items[0].Episode, items[1].Episode, season, episode)
	}
	// A number outlives its video, and a second series does not take over a numbered one.
	must(t, s.DeleteItem(ctx, backfill.ID))
	next := addItem(t, s, "next", boxingDay)
	items, err = s.AllocateEpisodes(ctx, kettle, false, []int64{next.ID})
	must(t, err)
	if items[0].Episode != 122606 {
		t.Errorf("next = %d", items[0].Episode)
	}
	items, err = s.AllocateEpisodes(ctx, "youtube:playlist:PL", false, []int64{next.ID})
	must(t, err)
	if items[0].SeriesKey != kettle || items[0].Episode != 122606 {
		t.Errorf("the number changed: %+v", items[0])
	}
}

func TestEpisodesPast99InADay(t *testing.T) {
	s, _ := openTest(t)
	add := func(day time.Time, count int, prefix string) []Item {
		var ids []int64
		for i := range count {
			ids = append(ids, addItem(t, s, prefix+string(rune('A'+i%26))+string(rune('a'+i/26)), day).ID)
		}
		items, err := s.AllocateEpisodes(t.Context(), kettle, false, ids)
		must(t, err)
		return items
	}
	first := add(boxingDay, 101, "1")
	if first[98].Episode != 122699 || first[99].Episode != 124001 || first[100].Episode != 124002 {
		t.Errorf("99th, 100th, 101st = %d, %d, %d", first[98].Episode, first[99].Episode, first[100].Episode)
	}
	newYearsEve := add(time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), 100, "2")
	if newYearsEve[98].Episode != 123199 || newYearsEve[99].Episode != 124003 {
		t.Errorf("busy second day = %d, %d", newYearsEve[98].Episode, newYearsEve[99].Episode)
	}
}

func TestEpisodeNumbersUnderConcurrency(t *testing.T) {
	s, _ := openTest(t)
	const count = 40
	ids := make([]int64, count)
	for i := range ids {
		ids[i] = addItem(t, s, string(rune('A'+i)), boxingDay).ID
	}
	var wait sync.WaitGroup
	failures := make(chan error, 2*count)
	for _, id := range slices.Concat(ids, ids) { // twice each: the second call must change nothing
		wait.Go(func() {
			_, err := s.AllocateEpisodes(context.Background(), kettle, false, []int64{id})
			failures <- err
		})
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		must(t, err)
	}
	var got []int
	for _, id := range ids {
		item, err := s.GetItem(t.Context(), id)
		must(t, err)
		got = append(got, item.Episode)
	}
	slices.Sort(got)
	for i, episode := range got {
		if episode != 122601+i {
			t.Fatalf("episodes = %v", got)
		}
	}
}

func TestShowFolders(t *testing.T) {
	s, _ := openTest(t)
	claim := func(series string, candidates ...string) string {
		folder, err := s.ClaimShowFolder(t.Context(), 1, series, candidates)
		must(t, err)
		return folder
	}
	if got := claim(kettle, "Copper Kettle [UCxxxx]"); got != "Copper Kettle [UCxxxx]" {
		t.Errorf("first = %q", got)
	}
	if got := claim(kettle, "Steel Kettle [UCxxxx]"); got != "Copper Kettle [UCxxxx]" {
		t.Errorf("after a rename = %q", got)
	}
	if got := claim("vimeo:channel:UCxxxx", "copper kettle [UCxxxx]", "Copper Kettle [UCxxxx-1]"); got != "Copper Kettle [UCxxxx-1]" {
		t.Errorf("another series = %q", got)
	}
	_, err := s.ClaimShowFolder(t.Context(), 1, "other", []string{"COPPER KETTLE [UCxxxx]"})
	wantErr(t, err, ErrDuplicate)
}

// ---- Account ----

func TestAccountAndSessions(t *testing.T) {
	s, c := openTest(t)
	ctx := t.Context()
	wantErr(t, s.CheckLogin(ctx, "cook", "whisk"), ErrBadLogin)
	must(t, s.CreateAccount(ctx, "cook", "whisk"))
	wantErr(t, s.CreateAccount(ctx, "other", "spoon"), ErrAccountExists)
	if exists, err := s.HasAccount(ctx); err != nil || !exists {
		t.Errorf("HasAccount = %v, %v", exists, err)
	}
	must(t, s.CheckLogin(ctx, "cook", "whisk"))
	wantErr(t, s.CheckLogin(ctx, "cook", "Whisk"), ErrBadLogin)
	wantErr(t, s.CheckLogin(ctx, "Cook", "whisk"), ErrBadLogin)

	token, err := s.CreateSession(ctx, time.Hour)
	must(t, err)
	must(t, s.CheckSession(ctx, token))
	wantErr(t, s.CheckSession(ctx, token+"x"), ErrNoSession)
	var stored int
	must(t, s.db.QueryRow("SELECT COUNT(*) FROM session WHERE CAST(token_hash AS TEXT) = ?", token).Scan(&stored))
	if stored != 0 {
		t.Error("the session token itself is stored")
	}
	c.advance(time.Hour)
	wantErr(t, s.CheckSession(ctx, token), ErrNoSession)

	token, err = s.CreateSession(ctx, time.Hour)
	must(t, err)
	must(t, s.SetPassword(ctx, "ladle"))
	wantErr(t, s.CheckSession(ctx, token), ErrNoSession)
	must(t, s.CheckLogin(ctx, "cook", "ladle"))
	token, err = s.CreateSession(ctx, time.Hour)
	must(t, err)
	must(t, s.DeleteSession(ctx, token))
	wantErr(t, s.CheckSession(ctx, token), ErrNoSession)
}

func TestSettings(t *testing.T) {
	s, _ := openTest(t)
	for _, want := range []string{"nightly", "stable", "pinned"} {
		if want != "nightly" {
			must(t, s.SetSetting(t.Context(), "channel", want))
		}
		if got, err := s.GetSetting(t.Context(), "channel", "nightly"); err != nil || got != want {
			t.Errorf("got %q, %v, want %q", got, err, want)
		}
	}
}

func TestSearchAndPages(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	for _, title := range []string{"100% wool", "100 kettles", "Under_score", "Kettle song"} {
		media := model.Media{Extractor: "example", ID: title, Title: title, Channel: "Copper", Site: "example.test"}
		_, _, err := s.AddItem(ctx, media, Route{})
		must(t, err)
		clock.advance(time.Second)
	}
	for search, want := range map[string]int{"100%": 1, "kettle": 2, "r_s": 1, "copper": 4, "Kettle song": 1, `\`: 0} {
		if got, err := s.CountItems(ctx, ItemQuery{Search: search}); got != want || err != nil {
			t.Errorf("%q finds %d, %v; want %d", search, got, err, want)
		}
	}
	page, err := s.ListItems(ctx, ItemQuery{Limit: 2, Offset: 2})
	must(t, err)
	if len(page) != 2 || page[0].Media.Title != "100 kettles" {
		t.Errorf("second page = %+v", page)
	}
	must(t, s.UpdateItemMedia(ctx, page[1].ID, page[1].Media))
	latest, err := s.ListItems(ctx, ItemQuery{LastChanged: true, Limit: 1})
	must(t, err)
	if latest[0].ID != page[1].ID {
		t.Errorf("last changed = %+v", latest)
	}
}

func TestCookies(t *testing.T) {
	s, clock := openTest(t)
	ctx := t.Context()
	must(t, s.SaveCookie(ctx, "example.test", "/config/a"))
	must(t, s.CookieWorked(ctx, "example.test"))
	cookies, err := s.ListCookies(ctx)
	must(t, err)
	if len(cookies) != 1 || !cookies[0].LastOKAt.Equal(clock.read()) {
		t.Errorf("cookies = %+v", cookies)
	}
	must(t, s.SaveCookie(ctx, "example.test", "/config/b"))
	if cookies, err = s.ListCookies(ctx); err != nil || cookies[0].Path != "/config/b" || !cookies[0].LastOKAt.IsZero() {
		t.Errorf("new cookies = %+v, %v", cookies, err)
	}
	must(t, s.DeleteCookie(ctx, "example.test"))
	wantErr(t, s.DeleteCookie(ctx, "example.test"), ErrNotFound)
}

func TestLibraryTotalsAndPreviews(t *testing.T) {
	s, _ := openTest(t)
	ctx := t.Context()
	libraries, err := s.ListLibraries(ctx)
	must(t, err)
	library := libraries[0].ID
	item, _, err := s.AddItem(ctx, model.Media{Extractor: "example", ID: "1"}, Route{LibraryID: library})
	must(t, err)
	enqueue(t, s, item.ID, "example.test")
	if busy, err := s.LibraryBusy(ctx, library); !busy || err != nil {
		t.Errorf("busy = %v, %v", busy, err)
	}
	must(t, s.CompleteJob(ctx, claim(t, s), library, []File{{LibraryID: library, Path: "a", Size: 2}, {LibraryID: library, Path: "b", Size: 3}}))
	totals, err := s.TotalsByLibrary(ctx)
	must(t, err)
	// A search for subtitles only counts while it runs.
	must(t, s.AskSubtitles(ctx, item.ID, english, "example.test"))
	if busy, _ := s.LibraryBusy(ctx, library); busy {
		t.Error("busy with a search that waits")
	}
	search := claim(t, s)
	if busy, _ := s.LibraryBusy(ctx, library); !busy {
		t.Error("not busy with a search that runs")
	}
	must(t, s.DropJob(ctx, search))
	if busy, _ := s.LibraryBusy(ctx, library); busy || totals[library] != (LibraryTotals{Items: 1, Bytes: 5}) {
		t.Errorf("busy = %v, totals = %+v", busy, totals)
	}

	preview := func(key string) string {
		folder, err := s.PreviewShowFolder(ctx, library, key, []string{"Tea", "Tea 2"})
		must(t, err)
		return folder
	}
	if got := preview("one"); got != "Tea" {
		t.Errorf("first preview = %q", got)
	}
	_, err = s.ClaimShowFolder(ctx, library, "one", []string{"tea"})
	must(t, err)
	if one, two := preview("one"), preview("two"); one != "tea" || two != "Tea 2" {
		t.Errorf("previews = %q, %q", one, two)
	}
}
