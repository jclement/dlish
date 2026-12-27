package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// probes is a site that answers when told to.
type probes struct {
	mu      sync.Mutex
	asked   []string
	running atomic.Int32
	most    atomic.Int32
	answer  chan error
}

func (p *probes) probe(ctx context.Context, link string) (model.Probe, error) {
	p.mu.Lock()
	p.asked = append(p.asked, link)
	p.mu.Unlock()
	p.most.Store(max(p.most.Load(), p.running.Add(1)))
	defer p.running.Add(-1)
	select {
	case err := <-p.answer:
		return model.Probe{Media: &model.Media{ID: link}}, err
	case <-ctx.Done():
		return model.Probe{}, ctx.Err()
	}
}

func (p *probes) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.asked)
}

func TestLookupsAskOnce(t *testing.T) {
	t.Parallel()
	site := &probes{answer: make(chan error)}
	l := newLookups(site.probe)
	defer l.stop()
	var all sync.WaitGroup
	ids := make(chan string, 5)
	for range 5 {
		all.Go(func() {
			found, err := l.find(t.Context(), " https://example.test/one ")
			if err != nil {
				t.Error(err)
				return
			}
			ids <- found.id
		})
	}
	site.answer <- nil
	all.Wait()
	first := <-ids
	for range 4 {
		if id := <-ids; id != first {
			t.Errorf("two answers for one link: %s and %s", first, id)
		}
	}
	if found, err := l.find(t.Context(), "https://example.test/one"); err != nil || found.id != first || site.count() != 1 {
		t.Errorf("asked %d times, %v", site.count(), err)
	}
	l.mu.Lock()
	l.expire(time.Now().Add(lookupKept))
	left := len(l.byID) + len(l.byURL) + len(l.keys) + len(l.order)
	l.mu.Unlock()
	if _, ok := l.get(first); ok || left != 0 {
		t.Errorf("%d entries outlived their time", left)
	}
}

func TestLookupFailuresAreNotKept(t *testing.T) {
	t.Parallel()
	site := &probes{answer: make(chan error, 2)}
	l := newLookups(site.probe)
	defer l.stop()
	site.answer <- errors.New("no")
	site.answer <- nil
	if _, err := l.find(t.Context(), "https://example.test/one"); err == nil {
		t.Error("the failure was lost")
	}
	if _, err := l.find(t.Context(), "https://example.test/one"); err != nil {
		t.Errorf("the second try: %v", err)
	}
}

func TestLookupsAreBounded(t *testing.T) {
	t.Parallel()
	site := &probes{answer: make(chan error)}
	l := newLookups(site.probe)
	var all sync.WaitGroup
	for i := range lookupsWaiting {
		all.Go(func() { _, _ = l.find(t.Context(), fmt.Sprintf("https://example.test/%d", i)) })
	}
	flying := func() int { l.mu.Lock(); defer l.mu.Unlock(); return len(l.flights) }
	for flying() < lookupsWaiting || site.count() < lookupsAtOnce {
		time.Sleep(time.Millisecond)
	}
	_, err := l.find(t.Context(), "https://example.test/more")
	if err == nil || asFailure(err).status != http.StatusTooManyRequests {
		t.Errorf("one too many: %v", err)
	}
	l.stop() // the server ends: everyone gets an answer
	all.Wait()
	if site.most.Load() > lookupsAtOnce {
		t.Errorf("%d lookups at once", site.most.Load())
	}
}

func TestLookupCacheIsBounded(t *testing.T) {
	t.Parallel()
	l := newLookups(func(context.Context, string) (model.Probe, error) { return model.Probe{Media: &model.Media{}}, nil })
	defer l.stop()
	for i := range lookupsMax + 5 {
		if _, err := l.find(t.Context(), fmt.Sprintf("https://example.test/%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(l.byID) != lookupsMax || len(l.byURL) != lookupsMax || len(l.keys) != lookupsMax {
		t.Errorf("kept %d, %d and %d", len(l.byID), len(l.byURL), len(l.keys))
	}
}
