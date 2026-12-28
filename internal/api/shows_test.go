package api

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func TestSubscribe(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	have := w.fake.Video("example.test", "have", nil)
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: have}, &found)
	var item Item
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &item)
	b.untilHave(item.ID)

	one := w.fake.Video("example.test", "one", nil)
	link := w.fake.List("example.test", "course", []any{have, one}, map[string]any{"title": "Tea course", "channel": "Kettle", "channel_id": "C1"})
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	if found.Listing.Entries[0].Known != "have" || found.Listing.Entries[1].Known != "" || !strings.Contains(fmt.Sprint(found.Destination), "Tea course") {
		t.Errorf("lookup: %+v", found)
	}
	preview := "/lookup/" + found.ID + "/preview"
	b.want(http.StatusOK, "POST", preview, PreviewRequest{Pick: &Pick{What: "all"}}, &found)
	if found.Picked == nil || *found.Picked != (PickCount{New: 1, Have: 1}) {
		t.Errorf("count: %+v", found.Picked)
	}
	b.want(http.StatusOK, "POST", preview, PreviewRequest{Pick: &Pick{What: "chosen"}}, &found) // no ticks yet
	b.want(http.StatusBadRequest, "POST", preview, PreviewRequest{Pick: &Pick{What: "since", Since: "yesterday"}}, nil)
	b.want(http.StatusBadRequest, "POST", "/shows", AddShowRequest{LookupID: found.ID, Pick: Pick{What: "none"}}, nil)

	var added AddedShow
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Subscribe: true, Pick: Pick{What: "all"}}, &added)
	if added.SubscriptionID == 0 || added.Counts.New != 1 {
		t.Fatalf("added: %+v", added)
	}
	path := fmt.Sprintf("/subscriptions/%d", added.SubscriptionID)
	var subscription Subscription
	for deadline := time.Now().Add(15 * time.Second); subscription.ItemCount != 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still %+v; yt-dlp ran %q", subscription, w.fake.Log())
		}
		b.want(http.StatusOK, "GET", path, nil, &subscription)
	}
	if subscription.Title != "Tea course" || subscription.SizeBytes == 0 || len(subscription.Latest) != 2 || subscription.EveryHours != 6 {
		t.Errorf("subscription: %+v", subscription)
	}

	// The pasted video is its channel's, so the playlist's show has one episode.
	if subscription.Watch == nil {
		t.Fatal("the subscription does not say where to watch it")
	}
	var show WatchShow
	b.want(http.StatusOK, "GET", "/shows?"+url.Values{"library": {fmt.Sprint(subscription.Watch.LibraryID)}, "key": {subscription.Watch.Key}}.Encode(), nil, &show)
	if show.Title != "Tea course" || len(show.Episodes) != 1 || show.NextID != show.Episodes[0].ItemID {
		t.Errorf("the show to watch: %+v", show)
	}

	change := SubscriptionChange{Paused: new(true)}
	b.want(http.StatusOK, "PUT", path, change, &subscription)
	b.want(http.StatusConflict, "POST", path+"/check", nil, nil)
	b.want(http.StatusBadRequest, "PUT", path, SubscriptionChange{LibraryID: new(int64(99))}, nil)
	b.want(http.StatusConflict, "DELETE", fmt.Sprintf("/libraries/%d", subscription.LibraryID), nil, nil)
	b.want(http.StatusOK, "DELETE", path, nil, nil)
	b.want(http.StatusNotFound, "GET", path, nil, nil)
	var all []Subscription
	b.want(http.StatusOK, "GET", "/subscriptions", nil, &all)
	if kept := b.untilHave(item.ID); len(all) != 0 || kept.State != model.ItemHave {
		t.Errorf("after unsubscribing: %+v", all)
	}
}

// What waits for one thing is one notice on Home, and a person can settle it.
func TestHolds(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var entries []any
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		entries = append(entries, w.fake.Video("example.test", name, nil))
		w.fake.OnDownload(name, `[ -f "$D/open" ] || fail "Sign in to confirm your age"`)
	}
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.List("example.test", "list", entries, nil)}, &found)
	var added AddedShow
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Subscribe: true, Pick: Pick{What: "all"}}, &added)
	var home Home
	untilHome := func(what string, met func() bool) {
		t.Helper()
		for deadline := time.Now().Add(15 * time.Second); !met(); time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("waited too long for %s: %+v", what, home)
			}
			b.want(http.StatusOK, "GET", "/home", nil, &home)
		}
	}
	// An answer made just as the hold begins may count it before its videos say so. The next one is right.
	untilHome("the hold", func() bool {
		return len(home.Holds) == 1 && len(home.NeedsYou) == 3 && len(home.Waiting) > 0 && home.Waiting[0].Job.Held != ""
	})
	if home.Holds[0] != (Hold{Count: 2, Site: "example.test"}) || len(home.NeedsYou) != 3 || home.Waiting[0].Job.Held == "" {
		t.Errorf("home: %+v", home)
	}
	var subscription Subscription
	b.want(http.StatusOK, "GET", fmt.Sprintf("/subscriptions/%d", added.SubscriptionID), nil, &subscription)
	if subscription.LoginSite != "example.test" {
		t.Errorf("subscription: %+v", subscription)
	}

	// Pasting one that waits says that it moved, not that it is there already.
	var moved Item
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: entries[4].(string)}, &found)
	if found.Existing == nil || !found.Existing.Job.Behind {
		t.Fatalf("lookup: %+v", found.Existing)
	}
	w.fake.Touch("open")
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &moved)
	if moved.ID != found.Existing.ID || moved.Job == nil || moved.Job.Behind || moved.Job.Held != "" {
		t.Errorf("moved: %+v", moved.Job)
	}
	b.untilHave(moved.ID)
	b.want(http.StatusOK, "POST", "/sites/example.test/retry", nil, nil)
	untilHome("the rest", func() bool { return len(home.Arrived) == 5 && len(home.Holds) == 0 })
}

// All of a channel is added in one transaction, and whoever asked waits for it.
func TestLongListing(t *testing.T) {
	if isRace {
		t.Skip("measures time; test:go runs it once more without the race detector")
	}
	w := newWorld(t)
	b := w.signedIn()
	b.want(http.StatusOK, "POST", "/queue/pause", nil, nil)
	entries := make([]any, 2000)
	for i := range entries {
		entries[i] = fmt.Sprintf("https://example.test/v%d", i)
	}
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.List("example.test", "long", entries, nil)}, &found)
	var last []ListingEntry
	b.want(http.StatusOK, "GET", "/lookup/"+found.ID+"/entries?page=20", nil, &last)
	if len(found.Listing.Entries) != entriesShown || len(last) != entriesShown || last[entriesShown-1].Index != 1999 {
		t.Errorf("pages of %d and %d", len(found.Listing.Entries), len(last))
	}
	var added AddedShow
	began := time.Now()
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Pick: Pick{What: "all"}}, &added)
	took := time.Since(began)
	t.Logf("adding took %v", took)
	if took > 3*time.Second { // a laptop takes 0.3 s
		t.Errorf("adding took %v", took)
	}
	var home Home
	b.want(http.StatusOK, "GET", "/home", nil, &home)
	if added.Counts.New != 2000 || home.QueuedCount != 2000 || len(home.Waiting) != homeQueued || home.Waiting[0].Media.Title != "Video v0" {
		t.Errorf("added %+v; Home shows %d of %d", added, len(home.Waiting), home.QueuedCount)
	}
	if next, err := w.store.NextJobs(t.Context(), 1, model.JobQueued); err != nil || next[0].Priority != store.PriorityBackfill {
		t.Errorf("next: %+v, %v", next, err)
	}
}
