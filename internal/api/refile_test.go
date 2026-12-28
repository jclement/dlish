package api

import (
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestRefileAgreement(t *testing.T) {
	w := newWorld(t)
	b := w.signedIn()
	b.want(http.StatusBadRequest, "POST", "/move-preview", MoveScope{}, nil)
	_, show := b.subscribeTo("one", "two")
	lib, err := w.store.GetLibrary(t.Context(), show.LibraryID)
	w.must(err)
	lib.Template = "New {channel} [{channel_id}]/Season {year}/S{year}E{episode} {title} [{id}]"
	w.must(w.store.UpdateLibrary(t.Context(), lib))
	scope := MoveScope{LibraryID: lib.ID}
	var plan MovePlan
	b.want(200, "POST", "/move-preview", scope, &plan)
	if len(plan.Videos) != 2 || plan.Videos[0].To == "" || plan.Token == "" {
		t.Fatal(plan)
	}
	var paths []string
	for _, v := range plan.Videos {
		paths = append(paths, v.Files...)
	}
	for _, name := range []string{"tvshow.nfo", ".jpg", ".info.json", ".mkv"} {
		if !strings.Contains(strings.Join(paths, " "), name) {
			t.Fatal(name, paths)
		}
	}
	b.want(200, "POST", "/moves/retry", nil, nil)
	b.want(200, "POST", "/moves/give-up", nil, nil)
	if stale := b.want(409, "POST", "/moves", MoveRequest{Scope: scope, Token: "different"}, nil); stale.Move == nil || stale.Move.Token != plan.Token {
		t.Fatal(stale)
	}
	w.must(os.WriteFile(plan.Videos[0].From, []byte("changed"), 0644))
	refused := b.want(409, "POST", "/moves", MoveRequest{Scope: scope, Token: plan.Token}, nil)
	if refused.Move == nil || refused.Move.Token == plan.Token || refused.Move.Videos[0].Why == "" {
		t.Fatal(refused)
	}
	var status Status
	b.want(200, "GET", "/status", nil, &status)
	if status.Moving != nil {
		t.Fatal(status)
	}
	scope = MoveScope{Selection: &DeleteScope{ItemIDs: []int64{plan.Videos[1].ID}}}
	b.want(200, "POST", "/move-preview", scope, &plan)
	b.want(200, "POST", "/moves", MoveRequest{Scope: scope, Token: plan.Token}, &status)
	for deadline := time.Now().Add(6 * time.Second); status.Moving != nil && status.Moving.Waiting != 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
		b.want(200, "GET", "/status", nil, &status)
	}
	if status.Moving == nil || status.Moving.Moved != 1 {
		t.Fatal(status.Moving)
	}
	b.want(200, "DELETE", "/moves", nil, nil)
}
