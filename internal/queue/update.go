// Keeping yt-dlp fresh: a daily look, one after an extractor failure, and going back.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
)

const (
	settingUpdateChecked = "ytdlp_checked_at" // Unix seconds
	settingUpdateProblem = "ytdlp_problem"

	updateEvery = 24 * time.Hour
	// updateJitter keeps every dlish in the world from asking at the same moment.
	updateJitter = 2 * time.Hour
	// failuresCheckEvery limits the extra checks that extractor failures cause.
	failuresCheckEvery = time.Hour
)

// updates is the state of looking for a newer yt-dlp.
type updates struct {
	mu      sync.Mutex
	ctx     context.Context // of Run; nil before it
	running bool
	checked time.Time // the last look, whatever came of it
	problem string
}

func (u *updates) load(ctx context.Context, from *store.Store) error {
	checked, err := from.GetSetting(ctx, settingUpdateChecked, "0")
	if err != nil {
		return err
	}
	if seconds, err := strconv.ParseInt(checked, 10, 64); err == nil && seconds > 0 {
		u.checked = time.Unix(seconds, 0)
	}
	u.problem, err = from.GetSetting(ctx, settingUpdateProblem, "")
	return err
}

func (u *updates) start(ctx context.Context) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.ctx = ctx
}

// UpdateStatus says whether an update runs now, and what the last one or a roll back needs explained.
func (q *Queue) UpdateStatus() (updating bool, problem string) {
	q.updates.mu.Lock()
	defer q.updates.mu.Unlock()
	return q.updates.running, q.updates.problem
}

// UpdateNow starts looking for a newer yt-dlp and returns at once. Changes.Status tells when it ends.
func (q *Queue) UpdateNow() error {
	if q.Versions.Status().Pinned {
		return updater.ErrPinned
	}
	q.startUpdate()
	return nil
}

func (q *Queue) startUpdate() {
	q.updates.mu.Lock()
	defer q.updates.mu.Unlock()
	ctx := q.updates.ctx
	if q.updates.running || ctx == nil || ctx.Err() != nil {
		return // the one that is running also hurries the jobs that wait
	}
	q.updates.running = true
	q.Changes.Status()
	q.workers.Go(func() { q.update(ctx) })
}

func (q *Queue) update(ctx context.Context) {
	bin, switched, err := q.Versions.Update(ctx)
	// Not running any more, before hurrying jobs: one that fails from here on starts another look.
	defer q.Changes.Status()
	q.updates.mu.Lock()
	q.updates.running = false
	q.updates.mu.Unlock()
	if ctx.Err() == nil {
		q.updates.mu.Lock()
		q.updates.checked = time.Now()
		q.updates.mu.Unlock()
		q.saveSetting(ctx, settingUpdateChecked, strconv.FormatInt(time.Now().Unix(), 10))
		switch {
		case err != nil && !errors.Is(err, updater.ErrBusy):
			slog.Warn("updating yt-dlp", "error", err)
			q.setProblem(ctx, fmt.Sprintf("yt-dlp could not be updated, so dlish keeps using %s. %s", bin.Version, Sentence(err)))
		case switched:
			slog.Info("yt-dlp was updated", "version", bin.Version)
			q.setProblem(ctx, "")
		case err == nil && !q.wasRolledBack():
			q.setProblem(ctx, "") // the last look failed and this one did not
		}
		q.hurryJobs(ctx, model.ErrExtractor)
	}
}

// wasRolledBack reports whether the problem on show is a roll back, which stays until a newer
// version replaces the one it is about.
func (q *Queue) wasRolledBack() bool { return len(q.Versions.Status().Rejected) > 0 }

// hurryJobs retries now what waited because of class.
func (q *Queue) hurryJobs(ctx context.Context, class model.ErrorClass) {
	items, err := q.Store.HurryJobs(ctx, class)
	if err != nil {
		slog.Error("retrying downloads", "error", err)
	}
	for _, id := range items {
		q.Changes.Item(id)
	}
	q.Wake()
}

// updateIsDue reports whether an extractor failure should cause a look for a newer version.
func (q *Queue) updateIsDue(ctx context.Context) bool {
	if !q.autoUpdate(ctx) || q.Versions.Status().Pinned {
		return false
	}
	q.updates.mu.Lock()
	defer q.updates.mu.Unlock()
	started := q.updates.ctx != nil && q.updates.ctx.Err() == nil
	return started && (q.updates.running || time.Since(q.updates.checked) > failuresCheckEvery)
}

func (q *Queue) autoUpdate(ctx context.Context) bool {
	on, err := q.Store.GetSetting(ctx, SettingAutoUpdate, "true")
	return err == nil && on == "true"
}

func (q *Queue) updateDaily(ctx context.Context) {
	for {
		q.updates.mu.Lock()
		next := q.updates.checked.Add(updateEvery)
		q.updates.mu.Unlock()
		// After a long stop the check is overdue: do it soon, but not in the rush of starting.
		wait := max(time.Until(next), time.Minute) + rand.N(updateJitter)
		if q.neverChecked() {
			wait = time.Minute
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if q.autoUpdate(ctx) {
			q.startUpdate()
		}
		// Look at the clock again only after this check has had time to finish.
		select {
		case <-ctx.Done():
			return
		case <-time.After(failuresCheckEvery):
		}
	}
}

func (q *Queue) neverChecked() bool {
	q.updates.mu.Lock()
	defer q.updates.mu.Unlock()
	return q.updates.checked.IsZero()
}

// ---- Going back ----

// RollBack returns to the version before the current one because a person asked.
func (q *Queue) RollBack(ctx context.Context) error {
	return q.goBack(ctx, q.Versions.Status().Current, "You went back from it.")
}

func (q *Queue) rollBack(ctx context.Context, bad, reason string) {
	err := q.goBack(ctx, bad, reason)
	if errors.Is(err, updater.ErrNotCurrent) {
		slog.Info("keeping a newer yt-dlp than the one that failed", "failed", bad)
	} else if err != nil {
		slog.Error("rolling yt-dlp back", "error", err)
	}
}

func (q *Queue) goBack(ctx context.Context, bad, reason string) error {
	bin, err := q.Versions.Rollback(bad, reason)
	if err != nil {
		if !errors.Is(err, updater.ErrNotCurrent) && !errors.Is(err, updater.ErrPinned) && !errors.Is(err, updater.ErrNothingOlder) {
			q.setProblem(ctx, "Could not go back to the previous version of yt-dlp. "+Sentence(err))
		}
		return err
	}
	slog.Warn("yt-dlp was rolled back", "from", bad, "to", bin.Version, "reason", reason)
	q.setProblem(ctx, fmt.Sprintf("dlish went back from yt-dlp %s to %s and will skip it. %s", bad, bin.Version, reason))
	q.hurryJobs(ctx, model.ErrExtractor)
	return nil
}

func (q *Queue) setProblem(ctx context.Context, problem string) {
	q.updates.mu.Lock()
	q.updates.problem = problem
	q.updates.mu.Unlock()
	q.saveSetting(ctx, settingUpdateProblem, problem)
	q.Changes.Status()
}

func (q *Queue) saveSetting(ctx context.Context, name, value string) {
	if err := q.Store.SetSetting(ctx, name, value); err != nil {
		slog.Error("saving a setting", "error", err)
	}
}
