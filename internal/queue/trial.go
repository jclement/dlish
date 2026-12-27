package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jclement/dlish/internal/store"
)

const (
	settingTrial = "ytdlp_trial"
	// votesToRollBack is how many videos of one site must prove a version worse.
	votesToRollBack = 2
)

// trial decides when a new yt-dlp is worse than the one before it.
//
// Counting failures is easy to fool: a site that changes breaks every version, and a run of deleted
// videos looks like a broken one. So each video that the current version cannot extract gets its
// retry from the previous version. Only when that works, on the same video, is it a vote against the
// current version. Two votes from one site roll it back, and any success of the current version on
// that site in between clears them, since then the site works and the trouble was passing.
type trial struct {
	mu    sync.Mutex
	store *store.Store
	state trialState
}

type trialState struct {
	Version string         `json:"version"` // the notes below are about this one
	Failed  map[int64]bool `json:"failed"`  // items it could not extract, waiting for a second opinion
	Votes   map[string]int `json:"votes"`   // by site
}

func (t *trial) load(ctx context.Context, from *store.Store) error {
	t.store = from
	text, err := from.GetSetting(ctx, settingTrial, "{}")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(text), &t.state); err != nil {
		return fmt.Errorf("reading the yt-dlp trial: %w", err)
	}
	return nil
}

// about starts afresh when the version changed. It needs mu.
func (t *trial) about(version string) {
	if t.state.Version != version || t.state.Failed == nil || t.state.Votes == nil {
		t.state = trialState{Version: version, Failed: map[int64]bool{}, Votes: map[string]int{}}
	}
}

// save keeps the notes across a restart. Losing them only delays a decision.
func (t *trial) save(ctx context.Context) {
	text, err := json.Marshal(t.state)
	if err == nil {
		err = t.store.SetSetting(ctx, settingTrial, string(text))
	}
	if err != nil {
		slog.Warn("saving the yt-dlp trial", "error", err)
	}
}

func (t *trial) wantsSecondOpinion(current string, itemID int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state.Version == current && t.state.Failed[itemID]
}

// failed notes an extractor failure. When both versions fail, neither is to blame.
func (t *trial) failed(ctx context.Context, version, site string, itemID int64, secondOpinion, hasPrevious bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case secondOpinion:
		delete(t.state.Failed, itemID)
	case version != "" && hasPrevious:
		t.about(version)
		t.state.Failed[itemID] = true
	default:
		return
	}
	t.save(ctx)
}

// succeeded notes a success. If this settles it, it returns the version to roll back from, and why.
// By now that may no longer be the one in use.
func (t *trial) succeeded(ctx context.Context, version, site string, itemID int64, secondOpinion bool) (bad, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if !secondOpinion {
		if t.state.Version == version && t.state.Votes[site] > 0 {
			delete(t.state.Votes, site)
			t.save(ctx)
		}
		return "", ""
	}
	if !t.state.Failed[itemID] {
		return "", "" // the current version changed while this ran
	}
	delete(t.state.Failed, itemID)
	t.state.Votes[site]++
	if t.state.Votes[site] >= votesToRollBack {
		bad = t.state.Version
		reason = fmt.Sprintf("It failed on %d videos from %s that the version before it, %s, could download.",
			t.state.Votes[site], site, version)
		t.state = trialState{}
	}
	t.save(ctx)
	return bad, reason
}
