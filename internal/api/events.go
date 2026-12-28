// Live updates. The queue only marks what changed; reading it and telling the browsers happens
// here, so neither a slow database nor a slow browser can hold a download up.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
)

const (
	// eventsBehind is how many events a browser may fall behind before it is dropped. It then
	// connects again and reloads what it shows, which costs less than catching up.
	eventsBehind = 64
	// eventsAtOnce is how many changed items are worth sending one by one.
	eventsAtOnce = 20
	// eventsGather collects changes that come together, such as a job ending and the next starting.
	eventsGather = 100 * time.Millisecond

	heartbeat      = 20 * time.Second
	eventWriteWait = 10 * time.Second
)

// hub passes messages to every open stream.
type hub struct {
	mu      sync.Mutex
	streams map[chan []byte]bool
	closed  bool
}

func newHub() *hub { return &hub{streams: map[chan []byte]bool{}} }

// join returns a channel of messages. It is closed when the stream must end.
func (h *hub) join() chan []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	stream := make(chan []byte, eventsBehind)
	if h.closed {
		close(stream)
		return stream
	}
	h.streams[stream] = true
	return stream
}

func (h *hub) leave(stream chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.drop(stream)
}

// drop needs mu.
func (h *hub) drop(stream chan []byte) {
	if h.streams[stream] {
		delete(h.streams, stream)
		close(stream)
	}
}

func (h *hub) send(event Event) {
	message, err := json.Marshal(event)
	if err != nil {
		slog.Error("encoding an event", "error", err)
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for stream := range h.streams {
		select {
		case stream <- message:
		default:
			h.drop(stream)
		}
	}
}

func (h *hub) isEmpty() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.streams) == 0
}

func (h *hub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for stream := range h.streams {
		h.drop(stream)
	}
}

// feedEvents turns the queue's changes into events until ctx ends.
func (s *Server) feedEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.Queue.Changes.Ready():
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(eventsGather):
		}
		changed := s.Queue.Changes.Take()
		if changed.Setup {
			s.writeExport(ctx)
		}
		if s.hub.isEmpty() {
			continue
		}
		if changed.Reload || len(changed.Items) > eventsAtOnce {
			s.hub.send(Event{Type: "resync"})
			continue
		}
		if err := s.sendChanges(ctx, changed); err != nil && ctx.Err() == nil {
			slog.Error("reading what changed", "error", err)
			s.hub.send(Event{Type: "resync"})
		}
	}
}

func (s *Server) sendChanges(ctx context.Context, changed queue.Changed) error {
	view, err := s.newView(ctx)
	if err != nil {
		return err
	}
	for _, id := range changed.Items {
		item, err := s.Store.GetItem(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		shown, err := view.item(ctx, item)
		if err != nil {
			return err
		}
		s.hub.send(Event{Type: "item", Item: &shown})
	}
	if changed.Shows {
		s.hub.send(Event{Type: "subscriptions"})
	}
	if changed.Status {
		current, err := s.status(ctx)
		if err != nil {
			return err
		}
		s.hub.send(Event{Type: "status", Status: &current})
	}
	return nil
}

func (s *Server) getEvents(w http.ResponseWriter, r *http.Request) {
	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("X-Accel-Buffering", "no") // nginx would otherwise hold events back
	// Join first: whatever changes after the page reloads is then sure to arrive.
	stream := s.hub.join()
	defer s.hub.leave(stream)
	write := func(text string) bool {
		setDeadlines(w, eventWriteWait)
		if _, err := w.Write([]byte(text)); err != nil {
			return false
		}
		return http.NewResponseController(w).Flush() == nil
	}
	if !write("retry: 2000\ndata: {\"type\":\"resync\"}\n\n") {
		return
	}
	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case message, open := <-stream:
			if !open || !write("data: "+string(message)+"\n\n") {
				return
			}
		case <-ticker.C:
			// A stream must not outlive its session.
			if s.requireSession(r) != nil || !write(": still here\n\n") {
				return
			}
		}
	}
}
