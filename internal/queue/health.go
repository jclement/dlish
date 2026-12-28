// Watching the disks behind the libraries.
package queue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sync"
	"syscall"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const (
	// healthWait is how long a check may take. A network share that went away can block for minutes.
	healthWait = 5 * time.Second
	// roomToResume is how much space must have come free before a full disk is tried again.
	roomToResume = 1 << 30
)

// LibraryHealth is the state of one library's folder.
type LibraryHealth struct {
	Problem               string // a sentence; empty when all is well
	FreeBytes, TotalBytes int64
}

type health struct {
	mu        sync.Mutex
	libraries map[int64]LibraryHealth
	checking  map[int64]*libraryCheck
}

// libraryCheck is one that has not come back.
type libraryCheck struct {
	done   chan struct{}
	isLate bool // it was given up on
}

// Health returns the last known state of each library, by ID. It never touches a disk.
func (q *Queue) Health() map[int64]LibraryHealth {
	q.health.mu.Lock()
	found := maps.Clone(q.health.libraries)
	q.health.mu.Unlock()
	q.mu.Lock()
	hold := q.hold
	q.mu.Unlock()
	if hold != nil {
		state := found[hold.libraryID]
		state.Problem = "The disk is full, so all downloads are waiting. They continue when 1 GB more is free."
		if found == nil {
			found = map[int64]LibraryHealth{}
		}
		found[hold.libraryID] = state
	}
	return found
}

func (q *Queue) watchLibraries(ctx context.Context) {
	q.CheckLibraries(ctx, true)
	ticker := time.NewTicker(q.schedule.health)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			q.CheckLibraries(ctx, false)
		}
	}
}

// CheckLibraries refreshes Health. With write set it also proves that files can be created, renamed
// and deleted; without, it only looks, so that disks may sleep. Call it when a library changed.
func (q *Queue) CheckLibraries(ctx context.Context, write bool) {
	libraries, err := q.Store.ListLibraries(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("checking libraries", "error", err)
		}
		return
	}
	before, isFirst := q.Health(), !q.knowsLibraries()
	fresh := make(map[int64]LibraryHealth, len(libraries))
	var mu sync.Mutex
	var checks sync.WaitGroup
	for _, library := range libraries {
		checks.Go(func() {
			state := q.checkLibrary(library, write || before[library.ID].Problem != "")
			mu.Lock()
			defer mu.Unlock()
			fresh[library.ID] = state
		})
	}
	checks.Wait()
	q.health.mu.Lock()
	q.health.libraries = fresh
	q.health.mu.Unlock()
	if isFirst {
		q.Wake()
	}
	for id, state := range q.Health() {
		if state.Problem != before[id].Problem {
			q.Changes.Status()
			q.Wake() // downloads for a library that is back can start
			return
		}
	}
}

// knowsLibraries reports whether the libraries were looked at since dlish started. No download starts
// before that.
func (q *Queue) knowsLibraries() bool {
	q.health.mu.Lock()
	defer q.health.mu.Unlock()
	return q.health.libraries != nil
}

// troubledLibraries lists those with a known problem. A download for one would only fail, and hold up
// downloads for the others.
func (q *Queue) troubledLibraries() []int64 {
	var troubled []int64
	for id, state := range q.Health() {
		if state.Problem != "" {
			troubled = append(troubled, id)
		}
	}
	return troubled
}

// noteTrouble records what a download found out about its library before the next check does.
func (q *Queue) noteTrouble(libraryID int64, problem string) {
	q.health.mu.Lock()
	state := q.health.libraries[libraryID]
	state.Problem = problem
	q.health.libraries[libraryID] = state
	q.health.mu.Unlock()
	q.Changes.Status()
}

// checkLibrary checks one library, and gives up on a disk that does not answer. Only one check of a library runs
// at a time, so that a dead disk does not collect them. Others wait for their turn.
func (q *Queue) checkLibrary(library model.Library, write bool) LibraryHealth {
	silent := LibraryHealth{Problem: fmt.Sprintf("The disk of %s does not answer.", library.Name)}
	limit := time.After(healthWait)
	mine := &libraryCheck{done: make(chan struct{})}
	for {
		other, isLate := q.beginCheck(library.ID, mine)
		if other == nil {
			break
		}
		if isLate {
			return silent
		}
		select {
		case <-other:
		case <-limit:
			return silent
		}
	}
	answer := make(chan LibraryHealth, 1)
	go func() {
		state := inspect(library, write)
		q.health.mu.Lock()
		delete(q.health.checking, library.ID)
		q.health.mu.Unlock()
		answer <- state
		close(mine.done)
	}()
	select {
	case state := <-answer:
		return state
	case <-limit:
		q.health.mu.Lock()
		mine.isLate = true
		q.health.mu.Unlock()
		return silent
	}
}

// beginCheck notes a check as running. If one runs already, it returns what closes when that is done, and
// whether it was given up on.
func (q *Queue) beginCheck(libraryID int64, mine *libraryCheck) (other <-chan struct{}, isLate bool) {
	q.health.mu.Lock()
	defer q.health.mu.Unlock()
	if running := q.health.checking[libraryID]; running != nil {
		return running.done, running.isLate
	}
	if q.health.checking == nil {
		q.health.checking = map[int64]*libraryCheck{}
	}
	q.health.checking[libraryID] = mine
	return nil, false
}

func inspect(library model.Library, write bool) LibraryHealth {
	check := filing.CheckMounted
	if write {
		check = filing.CheckLibrary
	}
	var state LibraryHealth
	switch err := check(library.Path); {
	case errors.Is(err, filing.ErrNotMounted):
		state.Problem = fmt.Sprintf("The disk of %s does not seem to be mounted: %s has no %s file. dlish changes nothing there until it is back.",
			library.Name, library.Path, filing.MarkerName)
		return state // the numbers would be those of some other disk
	case err != nil:
		state.Problem = Sentence(err)
	}
	state.FreeBytes, state.TotalBytes, _ = diskSpace(library.Path)
	return state
}

func diskSpace(path string) (free, total int64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, fmt.Errorf("measuring the disk of %s: %w", path, err)
	}
	// The types of these fields differ between systems.
	size := int64(stat.Bsize)
	return int64(stat.Bavail) * size, int64(stat.Blocks) * size, nil
}

// ---- A full disk ----

// diskHold stops the whole queue until a full disk has room again. It is not stored: after a
// restart the first download finds out anew.
type diskHold struct {
	libraryID int64
	path      string
	freeThen  int64
	measure   func(path string) (free, total int64, err error)
}

func (h *diskHold) isOver() bool {
	free, _, err := h.measure(h.path)
	return err == nil && free >= h.freeThen+roomToResume
}

// holdFor stops the queue if an item's library is full, and reports whether it did.
func (q *Queue) holdFor(ctx context.Context, item store.Item) bool {
	library, err := q.library(ctx, item)
	if err != nil {
		return false
	}
	free, _, err := diskSpace(library.Path)
	if err != nil || free >= roomToResume {
		return false
	}
	q.setHold(&diskHold{libraryID: library.ID, path: library.Path, freeThen: free, measure: diskSpace})
	return true
}

func (q *Queue) setHold(hold *diskHold) {
	q.mu.Lock()
	changed := (q.hold == nil) != (hold == nil)
	q.hold = hold
	q.mu.Unlock()
	if changed {
		q.Changes.Status()
	}
}

func (q *Queue) liftHold() { q.setHold(nil) }
