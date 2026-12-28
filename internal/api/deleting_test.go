package api

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func shownAs(videos []PlannedVideo) (shown []ShownVideo) {
	for _, video := range videos {
		shown = append(shown, ShownVideo{video.ItemID, video.Key, video.HasFiles})
	}
	return shown
}

// yesTo is the answer of someone who reads a plan and ticks nothing.
func yesTo(scope DeleteScope, plan DeletePlan) DeleteRequest {
	return DeleteRequest{Scope: scope, Agreed: DeleteAgreement{Goes: shownAs(plan.Goes), Stays: shownAs(slices.Concat(plan.Choose, plan.Stays))}}
}

// untilDeleted waits until no video waits to be deleted, and returns the status then.
func (b *browser) untilDeleted() (status Status) {
	b.w.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		status = Status{}
		b.want(http.StatusOK, "GET", "/status", nil, &status)
		if status.Deleting == nil || status.Deleting.Waiting == 0 {
			return status
		}
		if time.Now().After(deadline) {
			b.w.t.Fatalf("still deleting: %+v", status.Deleting)
		}
	}
}

func TestDeleteSubscriptionWithItsVideos(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	path, subscription := b.subscribeTo("one", "two")
	scope := DeleteScope{SubscriptionIDs: []int64{subscription.ID}}
	var plan DeletePlan
	b.want(http.StatusOK, "POST", "/delete-preview", scope, &plan)
	if len(plan.Goes) != 2 || plan.SizeBytes == 0 || plan.Goes[0].SizeBytes == 0 || plan.Goes[0].WantedBy == nil || plan.Choose == nil || plan.Stays == nil ||
		plan.LeftFiles == nil || plan.ShowFiles == nil || len(plan.Subscriptions) != 1 {
		t.Fatalf("plan: %+v", plan)
	}

	// A yes to anything but the whole list is refused with the list as it is now.
	short := DeleteRequest{Scope: scope, Agreed: DeleteAgreement{Goes: shownAs(plan.Goes[:1])}}
	refused := b.want(http.StatusConflict, "POST", "/deletions", short, nil)
	if refused.Delete == nil || len(refused.Delete.Goes) != 2 {
		t.Errorf("refused with %+v", refused)
	}
	b.want(http.StatusOK, "GET", path, nil, &subscription)
	if subscription.ItemCount != 2 {
		t.Errorf("a refused deletion deleted: %+v", subscription)
	}

	b.want(http.StatusOK, "POST", "/deletions", yesTo(scope, plan), nil)
	b.want(http.StatusNotFound, "GET", path, nil, nil)
	if status := b.untilDeleted(); status.Deleting != nil {
		t.Errorf("a report on what went well: %+v", status.Deleting)
	}
	var items []Item
	b.want(http.StatusOK, "GET", "/items?state=deleted", nil, &items)
	if len(items) != 2 {
		t.Errorf("deleted: %+v", items)
	}
	untilExport(w, `state: "deleted"`)
	b.want(http.StatusNotFound, "POST", "/delete-preview", scope, nil)
	b.want(http.StatusConflict, "POST", "/delete-preview", DeleteScope{ItemIDs: []int64{plan.Goes[0].ItemID}}, nil)
}

func TestDeletionsAreChecked(t *testing.T) {
	t.Parallel()
	b := newWorld(t).signedIn()
	b.want(http.StatusBadRequest, "POST", "/delete-preview", DeleteScope{}, nil)
	b.want(http.StatusBadRequest, "POST", "/delete-preview", DeleteScope{ItemIDs: make([]int64, mostDeleted+1)}, nil)
	b.want(http.StatusBadRequest, "POST", "/delete-preview", DeleteScope{Shows: []ShowPlace{{LibraryID: 1}}}, nil)
	b.want(http.StatusBadRequest, "POST", "/deletions", DeleteRequest{}, nil)
	b.want(http.StatusNotFound, "POST", "/deletions", DeleteRequest{Scope: DeleteScope{SubscriptionIDs: []int64{99}}}, nil)
}

// Someone puts a file of their own in a video's place, and hears that it was kept until they say it is fine.
func TestDeletionReport(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	b.subscribeTo("one", "two")
	var items []Item
	b.want(http.StatusOK, "GET", "/items?state=have", nil, &items)
	scope := DeleteScope{ItemIDs: []int64{items[0].ID, items[1].ID}}
	file := items[0].Files[slices.IndexFunc(items[0].Files, func(file File) bool { return file.Kind == string(filing.FileMedia) })].Path
	w.must(os.WriteFile(file, []byte("a better copy"), 0o644))
	var plan DeletePlan
	b.want(http.StatusOK, "POST", "/delete-preview", scope, &plan)
	if len(plan.Goes) != 1 || len(plan.Stays) != 1 || plan.Stays[0].Why != "changed" || plan.Stays[0].ItemID != items[0].ID {
		t.Fatalf("plan: %+v", plan)
	}
	// The question did not know of the new file yet.
	both := DeleteRequest{Scope: scope, Agreed: DeleteAgreement{Goes: shownAs(slices.Concat(plan.Goes, plan.Stays))}}
	for i := range both.Agreed.Goes {
		both.Agreed.Goes[i].HasFiles = true
	}
	b.want(http.StatusOK, "POST", "/deletions", both, nil)
	if status := b.untilDeleted(); status.Deleting == nil || status.Deleting.Total != 2 || status.Deleting.Kept != 1 || status.Deleting.Unsubscribed == nil {
		t.Errorf("report: %+v", status.Deleting)
	}
	b.want(http.StatusOK, "GET", "/items?state=have", nil, &items)
	if len(items) != 1 || items[0].State != model.ItemHave {
		t.Errorf("left: %+v", items)
	}
	var status Status
	b.want(http.StatusOK, "DELETE", "/deletions", nil, &status)
	if status.Deleting != nil {
		t.Errorf("still reported: %+v", status.Deleting)
	}
}

// The disk is away, so nothing goes yet. Meanwhile someone asks for one of the videos, and someone stops the rest.
func TestThinkingAgain(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	_, subscription := b.subscribeTo("one", "two", "three")
	library, err := w.store.GetLibrary(t.Context(), subscription.LibraryID)
	w.must(err)
	w.must(os.Remove(filepath.Join(library.Path, filing.MarkerName)))
	// Over HTTP the disk would have to go just after the answer.
	_, err = w.store.BeginDeletion(t.Context(), store.Scope{Shows: []int64{subscription.ID}}, func(doom store.Doom) (store.Chosen, error) {
		chosen := store.Chosen{}
		for _, video := range doom.Videos {
			chosen[video.ItemID] = true
		}
		return chosen, nil
	})
	w.must(err)

	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.Video("example.test", "one", nil)}, &found)
	if found.Existing == nil || !found.Existing.IsDoomed {
		t.Fatalf("found %+v", found.Existing)
	}
	var item Item
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID, Again: true}, &item)
	if item.IsDoomed || item.State != model.ItemHave {
		t.Errorf("kept: %+v", item)
	}
	var status Status
	b.want(http.StatusOK, "POST", "/deletions/stop", nil, &status)
	if now := status.Deleting; now == nil || now.Total != 2 || now.Stopped != 2 || now.Waiting != 0 || len(now.Unsubscribed) != 1 {
		t.Errorf("report: %+v", now)
	}
	b.want(http.StatusOK, "DELETE", "/deletions", nil, &status)
	var items []Item
	b.want(http.StatusOK, "GET", "/items?state=have", nil, &items)
	if len(items) != 3 {
		t.Errorf("left: %+v", items)
	}
}
