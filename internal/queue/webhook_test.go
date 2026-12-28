package queue

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

type brokenRollback struct{ Versions }

func (brokenRollback) Rollback(string, string) (updater.Binary, error) {
	return updater.Binary{}, errors.New("cannot switch versions")
}

func TestWebhookRollback(t *testing.T) {
	w := newWorld(t)
	w.queue.Versions = brokenRollback{w.queue.Versions}
	if err := w.queue.RollBack(t.Context()); err == nil {
		t.Fatal("expected rollback failure")
	}
	problem, err := w.store.GetSetting(t.Context(), settingUpdateProblem, "")
	w.must(err)
	if !strings.Contains(problem, "Cannot switch versions") {
		t.Fatal("missing rollback problem", problem)
	}
}

func TestWebhookSubscription(t *testing.T) {
	for _, problem := range []string{"HTTP Error 503: Service Unavailable", "Sign in to confirm your age"} {
		w := newWorld(t)
		ctx := t.Context()
		show, _ := w.addShow(w.fake.List("example.test", "list", []any{}, nil), Pick{What: PickNone}, true)
		w.must(w.store.SaveWebhook(ctx, store.Webhook{Address: "https://example.test", Problems: true}))
		h, err := w.store.Webhook(ctx)
		w.must(err)
		w.fake.OnProbe("list", "fail '"+problem+"'")
		for i := range 3 {
			w.queue.checkShow(ctx, w.show(show.ID))
			n, err := w.store.NextNotice(ctx, h, time.Now().Add(time.Hour))
			w.must(err)
			want := 1
			if i == 0 && strings.Contains(problem, "503") {
				want = 0
			}
			if n.Count != want {
				t.Errorf("%s, check %d: got %d, want %d", problem, i+1, n.Count, want)
			}
		}
	}
}
