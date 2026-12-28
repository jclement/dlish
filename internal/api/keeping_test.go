package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

// untilExport waits until the export holds every text, and returns it.
func untilExport(w *world, texts ...string) string {
	w.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		content, err := os.ReadFile(filepath.Join(w.config, exportFile))
		w.must(err)
		missing := ""
		for _, text := range texts {
			if !strings.Contains(string(content), text) {
				missing = text
			}
		}
		if missing == "" {
			return string(content)
		}
		if time.Now().After(deadline) {
			w.t.Fatalf("the export lacks %q:\n%s", missing, content)
		}
	}
}

func TestSkipKeepAndDelete(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var entries []any
	for i, name := range []string{"one", "two", "three"} {
		entries = append(entries, w.fake.Video("example.test", name, map[string]any{"timestamp": time.Now().AddDate(0, 0, -i).Unix()}))
	}
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.List("example.test", "list", entries, map[string]any{"title": "Tea"})}, &found)
	preview := "/lookup/" + found.ID + "/preview"
	skip := &Skip{Words: []string{" three ", ""}}
	b.want(http.StatusOK, "POST", preview, PreviewRequest{Pick: &Pick{What: "all"}, Skip: skip}, &found)
	if *found.Picked != (PickCount{New: 2, Skipped: 1}) {
		t.Errorf("count: %+v", found.Picked)
	}
	for _, bad := range []Skip{{LongerThanSeconds: -1}, {ShorterThanSeconds: 60, LongerThanSeconds: 30}, {Words: []string{strings.Repeat("a", 101)}}} {
		b.want(http.StatusBadRequest, "POST", preview, PreviewRequest{Pick: &Pick{What: "all"}, Skip: &bad}, nil)
	}
	var added AddedShow
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Subscribe: true, Pick: Pick{What: "all"}, Skip: skip}, &added)
	path := fmt.Sprintf("/subscriptions/%d", added.SubscriptionID)
	var subscription Subscription
	for deadline := time.Now().Add(15 * time.Second); subscription.ItemCount != 2; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("still %+v", subscription)
		}
		b.want(http.StatusOK, "GET", path, nil, &subscription)
	}
	if len(subscription.Skip.Words) != 1 || subscription.Skip.Words[0] != "three" || subscription.KeepLast != 0 {
		t.Errorf("subscription: %+v", subscription)
	}

	var comes KeepPreview
	b.want(http.StatusOK, "POST", path+"/keep-preview", KeepRequest{KeepLast: new(1)}, &comes)
	if len(comes.Videos) != 0 {
		t.Errorf("nobody has watched it, and still it goes: %+v", comes)
	}
	b.want(http.StatusOK, "POST", path+"/keep-preview", KeepRequest{KeepLast: new(1), DeleteUnwatched: new(true)}, &comes)
	if len(comes.Videos) != 1 || comes.SizeBytes == 0 || comes.Videos[0].Title != "Video two" || comes.Videos[0].PublishedAt == nil {
		t.Errorf("preview: %+v", comes)
	}
	b.want(http.StatusBadRequest, "POST", path+"/keep-preview", KeepRequest{KeepDays: new(-1)}, nil)
	change := SubscriptionChange{Skip: &Skip{Shorts: true, LongerThanSeconds: 3600},
		Keep: &KeepRequest{KeepLast: new(1), KeepDays: new(30), DeleteUnwatched: new(true)}}
	refused := b.want(http.StatusConflict, "PUT", path, change, nil)
	if refused.Keep == nil || len(refused.Keep.Videos) != 1 || refused.Keep.Videos[0].ItemID != comes.Videos[0].ItemID {
		t.Errorf("refused with %+v", refused)
	}
	b.want(http.StatusOK, "GET", path, nil, &subscription)
	if subscription.KeepLast != 0 || subscription.ItemCount != 2 {
		t.Errorf("a refused change was saved: %+v", subscription)
	}
	change.Agreed = []int64{comes.Videos[0].ItemID}
	b.want(http.StatusOK, "PUT", path, change, &subscription)
	if subscription.KeepLast != 1 || subscription.KeepDays != 30 || !subscription.DeleteUnwatched || !subscription.Skip.Shorts || len(subscription.Skip.Words) != 0 {
		t.Errorf("changed: %+v", subscription)
	}
	// A change leaves everything else alone, whatever the page that sends it was showing.
	before := subscription
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Keep: &KeepRequest{KeepDays: new(40)}, Agreed: change.Agreed}, &subscription)
	if subscription.KeepDays != 40 || subscription.KeepLast != 1 || !subscription.DeleteUnwatched || !subscription.Skip.Shorts || subscription.LibraryID != before.LibraryID {
		t.Errorf("a change of one limit changed more: %+v", subscription)
	}
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Keep: &KeepRequest{KeepDays: new(30)}, Agreed: change.Agreed}, &subscription)
	export := untilExport(w, "keep_last: 1", "keep_days: 30", "delete_unwatched: true", "skip_shorts: true", "skip_longer_than_seconds: 3600", `id: "two"`, `state: "deleted"`)
	if strings.Contains(export, `id: "one"`) {
		t.Errorf("export:\n%s", export)
	}

	var items []Item
	b.want(http.StatusOK, "GET", "/items?state=have", nil, &items)
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	var question DeletePreview
	b.want(http.StatusOK, "GET", fmt.Sprintf("/items/%d/delete-preview", items[0].ID), nil, &question)
	if len(question.Goes) != len(items[0].Files) || len(question.Stays) != 0 || len(question.Missing) != 0 || question.IsUnsure {
		t.Errorf("question: %+v", question)
	}
	var deleted DeletedItem
	remove := fmt.Sprintf("/items/%d", items[0].ID)
	b.want(http.StatusOK, "DELETE", remove, nil, &deleted)
	if deleted.Item.State != model.ItemDeleted || deleted.Left == nil || len(deleted.Item.Files) != 0 || deleted.Problem != "" {
		t.Errorf("deleted: %+v", deleted)
	}
	b.want(http.StatusConflict, "DELETE", remove, nil, nil)
	b.want(http.StatusConflict, "GET", remove+"/delete-preview", nil, nil)
	b.want(http.StatusNotFound, "DELETE", "/items/999", nil, nil)
	untilExport(w, `id: "one"`)
}

// subscribeTo subscribes to a list of videos, the first the newest, and waits until they are there.
func (b *browser) subscribeTo(names ...string) (path string, got Subscription) {
	b.w.t.Helper()
	var entries []any
	for i, name := range names {
		entries = append(entries, b.w.fake.Video("example.test", name, map[string]any{"timestamp": time.Now().AddDate(0, 0, -i).Unix()}))
	}
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: b.w.fake.List("example.test", "list", entries, nil)}, &found)
	var added AddedShow
	b.want(http.StatusOK, "POST", "/shows", AddShowRequest{LookupID: found.ID, Subscribe: true, Pick: Pick{What: "all"}}, &added)
	path = fmt.Sprintf("/subscriptions/%d", added.SubscriptionID)
	for deadline := time.Now().Add(15 * time.Second); got.ItemCount != len(names); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.w.t.Fatalf("still %+v", got)
		}
		b.want(http.StatusOK, "GET", path, nil, &got)
	}
	return path, got
}

// While a subscription is paused its limits pile up work, which going on would do at once.
func TestResumeAsksFirst(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	path, got := b.subscribeTo("one", "two", "three")
	limits := &KeepRequest{KeepLast: new(1), DeleteUnwatched: new(true)}
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Paused: new(true)}, &got)
	w.must(w.store.ChangeSubscription(t.Context(), got.ID, func(show *store.Show) error { return limits.apply(&show.Keep) }))

	refused := b.want(http.StatusConflict, "PUT", path, SubscriptionChange{Paused: new(false)}, nil)
	if refused.Keep == nil || len(refused.Keep.Videos) != 2 || refused.Keep.Videos[0].Title != "Video two" {
		t.Fatalf("refused with %+v", refused)
	}
	b.want(http.StatusConflict, "PUT", path, SubscriptionChange{Paused: new(false), Agreed: []int64{refused.Keep.Videos[0].ItemID}}, nil)
	b.want(http.StatusOK, "GET", path, nil, &got)
	if !got.Paused || got.ItemCount != 3 {
		t.Errorf("went on without a yes: %+v", got)
	}
	// Whatever deletes nothing needs no question.
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Skip: &Skip{Shorts: true}}, &got)
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Paused: new(false), Agreed: []int64{refused.Keep.Videos[0].ItemID, refused.Keep.Videos[1].ItemID}}, &got)
	if got.Paused {
		t.Errorf("still paused: %+v", got)
	}
}

// How many videos a limit cannot place is for the page of one subscription. The list would work it out for all.
func TestUnclearCount(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	path, got := b.subscribeTo("one", "two")
	for _, item := range got.Latest {
		known, err := w.store.GetItem(t.Context(), item.ID)
		w.must(err)
		known.Media.PublishedAt = time.Time{}
		w.must(w.store.UpdateItemMedia(t.Context(), item.ID, known.Media))
	}
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Keep: &KeepRequest{KeepLast: new(1), DeleteUnwatched: new(true)}}, &got)
	var all []Subscription
	b.want(http.StatusOK, "GET", "/subscriptions", nil, &all)
	if got.UnclearCount != 2 || len(all) != 1 || all[0].UnclearCount != 0 {
		t.Errorf("one: %d, in the list: %+v", got.UnclearCount, all)
	}
}

// slowBody hands out its end only after something else has happened.
type slowBody struct {
	parts []string
	wait  func()
}

func (b *slowBody) Read(into []byte) (int, error) {
	if len(b.parts) == 0 {
		return 0, io.EOF
	}
	if len(b.parts) == 1 {
		b.wait()
	}
	n := copy(into, b.parts[0])
	b.parts = b.parts[1:]
	return n, nil
}

// A change that arrives slowly does not write back what was lifted meanwhile.
func TestSlowChange(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	path, got := b.subscribeTo("one")
	b.want(http.StatusOK, "PUT", path, SubscriptionChange{Keep: &KeepRequest{KeepLast: new(1)}}, &got)
	body := &slowBody{parts: []string{`{"skip": {"shorts": `, `true}}`}, wait: func() {
		time.Sleep(300 * time.Millisecond) // until the server has begun to read
		b.want(http.StatusOK, "PUT", path, SubscriptionChange{Keep: &KeepRequest{KeepLast: new(0)}}, nil)
	}}
	request, err := http.NewRequestWithContext(t.Context(), "PUT", w.http.URL+prefix+path, body)
	w.must(err)
	request.Header.Set("Content-Type", "application/json")
	response, err := b.client.Do(request)
	w.must(err)
	w.must(response.Body.Close())
	b.want(http.StatusOK, "GET", path, nil, &got)
	if response.StatusCode != http.StatusOK || !got.Skip.Shorts || got.KeepLast != 0 {
		t.Errorf("answered %d, now %+v", response.StatusCode, got)
	}
}

func TestTakeOffTheList(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	_, got := b.subscribeTo("one")
	item := got.Latest[0]
	path := fmt.Sprintf("/items/%d", item.ID)
	b.want(http.StatusConflict, "POST", path+"/missing", nil, nil)
	for _, file := range item.Files {
		w.must(os.Remove(file.Path))
	}
	b.want(http.StatusConflict, "DELETE", path, nil, nil)
	b.want(http.StatusOK, "POST", path+"/missing", nil, &item)
	if item.State != model.ItemMissing {
		t.Errorf("item: %+v", item)
	}
	var cards []WatchCard
	b.want(http.StatusOK, "GET", "/watch/cards", nil, &cards)
	if len(cards) != 0 {
		t.Errorf("still on Watch: %+v", cards)
	}
	b.want(http.StatusNotFound, "POST", "/items/999/missing", nil, nil)
}
