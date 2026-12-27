package api

import (
	"fmt"
	"net/http"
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

	change := SubscriptionChange{LibraryID: subscription.LibraryID, Paused: true}
	b.want(http.StatusOK, "PUT", path, change, &subscription)
	b.want(http.StatusConflict, "POST", path+"/check", nil, nil)
	b.want(http.StatusBadRequest, "PUT", path, SubscriptionChange{LibraryID: 99}, nil)
	b.want(http.StatusConflict, "DELETE", fmt.Sprintf("/libraries/%d", subscription.LibraryID), nil, nil)
	b.want(http.StatusOK, "DELETE", path, nil, nil)
	b.want(http.StatusNotFound, "GET", path, nil, nil)
	var all []Subscription
	b.want(http.StatusOK, "GET", "/subscriptions", nil, &all)
	if kept := b.untilHave(item.ID); len(all) != 0 || kept.State != model.ItemHave {
		t.Errorf("after unsubscribing: %+v", all)
	}
}

func TestLongListing(t *testing.T) {
	t.Parallel()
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
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Pick: Pick{What: "all"}}, &added)
	var home Home
	b.want(http.StatusOK, "GET", "/home", nil, &home)
	if added.Counts.New != 2000 || home.QueuedCount != 2000 || len(home.Waiting) != homeQueued || home.Waiting[0].Media.Title != "Video v0" {
		t.Errorf("added %+v; Home shows %d of %d", added, len(home.Waiting), home.QueuedCount)
	}
	if next, err := w.store.NextJobs(t.Context(), 1, model.JobQueued); err != nil || next[0].Priority != store.PriorityBackfill {
		t.Errorf("next: %+v, %v", next, err)
	}
}
