package api

import (
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
)

// yesTo is the answer of someone who reads a plan and ticks nothing.
func yesTo(scope DeleteScope, plan DeletePlan) DeleteRequest {
	yes := DeleteRequest{Scope: scope}
	for _, video := range plan.Goes {
		yes.Agreed.Goes = append(yes.Agreed.Goes, video.ItemID)
	}
	for _, video := range slices.Concat(plan.Choose, plan.Stays) {
		yes.Agreed.Stays = append(yes.Agreed.Stays, video.ItemID)
	}
	return yes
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
	short := DeleteRequest{Scope: scope, Agreed: DeleteAgreement{Goes: []int64{plan.Goes[0].ItemID}}}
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
	both := DeleteRequest{Scope: scope, Agreed: DeleteAgreement{Goes: scope.ItemIDs}}
	b.want(http.StatusOK, "POST", "/deletions", both, nil)
	if status := b.untilDeleted(); status.Deleting == nil || *status.Deleting != (Deleting{Total: 2, Kept: 1}) {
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
