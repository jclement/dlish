package queue

import (
	"errors"
	"strings"
	"testing"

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
