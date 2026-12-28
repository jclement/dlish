package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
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
	b.want(http.StatusOK, "POST", path+"/keep-preview", KeepRequest{KeepLast: 1}, &comes)
	if comes.Count != 0 {
		t.Errorf("nobody has watched it, and still it goes: %+v", comes)
	}
	b.want(http.StatusOK, "POST", path+"/keep-preview", KeepRequest{KeepLast: 1, DeleteUnwatched: true}, &comes)
	if comes.Count != 1 || comes.SizeBytes == 0 {
		t.Errorf("preview: %+v", comes)
	}
	b.want(http.StatusBadRequest, "POST", path+"/keep-preview", KeepRequest{KeepDays: -1}, nil)
	change := SubscriptionChange{LibraryID: subscription.LibraryID, KeepLast: 1, KeepDays: 30, DeleteUnwatched: true, Skip: Skip{Shorts: true, LongerThanSeconds: 3600}}
	b.want(http.StatusOK, "PUT", path, change, &subscription)
	if subscription.KeepLast != 1 || subscription.KeepDays != 30 || !subscription.DeleteUnwatched || !subscription.Skip.Shorts || len(subscription.Skip.Words) != 0 {
		t.Errorf("changed: %+v", subscription)
	}
	export := untilExport(w, "keep_last: 1", "keep_days: 30", "delete_unwatched: true", "skip_shorts: true", "skip_longer_than_seconds: 3600", `id: "two"`, `state: "deleted"`)
	if strings.Contains(export, `id: "one"`) {
		t.Errorf("export:\n%s", export)
	}

	var items []Item
	b.want(http.StatusOK, "GET", "/items?state=have", nil, &items)
	if len(items) != 1 {
		t.Fatalf("items: %+v", items)
	}
	var deleted DeletedItem
	remove := fmt.Sprintf("/items/%d", items[0].ID)
	b.want(http.StatusOK, "DELETE", remove, nil, &deleted)
	if deleted.Item.State != model.ItemDeleted || deleted.Left == nil || len(deleted.Item.Files) != 0 || deleted.Problem != "" {
		t.Errorf("deleted: %+v", deleted)
	}
	b.want(http.StatusConflict, "DELETE", remove, nil, nil)
	b.want(http.StatusNotFound, "DELETE", "/items/999", nil, nil)
	untilExport(w, `id: "one"`)
}
