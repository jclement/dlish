package api

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// listen opens an event stream and returns its events. The channel closes with the stream.
func (b *browser) listen() <-chan Event {
	b.w.t.Helper()
	response := b.send("GET", "/events", nil)
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/event-stream" {
		b.w.t.Fatalf("events answered %d %v", response.StatusCode, response.Header)
	}
	events := make(chan Event, 1000)
	go func() {
		defer close(events)
		defer func() { _ = response.Body.Close() }()
		lines := bufio.NewScanner(response.Body)
		lines.Buffer(nil, 1<<20)
		for lines.Scan() {
			if data, found := strings.CutPrefix(lines.Text(), "data: "); found {
				var event Event
				if json.Unmarshal([]byte(data), &event) == nil {
					events <- event
				}
			}
		}
	}()
	return events
}

func next(t *testing.T, events <-chan Event) Event {
	t.Helper()
	select {
	case event, open := <-events:
		if !open {
			t.Fatal("the stream ended")
		}
		return event
	case <-time.After(10 * time.Second):
		t.Fatal("no event came")
	}
	return Event{}
}

func TestEventStream(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	events := b.listen()
	if first := next(t, events); first.Type != "resync" {
		t.Fatalf("the first event is %+v", first)
	}
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `progress media.f1.mp4 100 1000; until [ -f "$D/go" ]; do sleep 0.05; done`)
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, nil)
	for {
		event := next(t, events)
		if event.Type == "item" && event.Item.Job != nil && event.Item.Job.Progress != nil && event.Item.Job.Progress.Percent > 0 {
			break
		}
	}
	w.fake.Touch("go")
	for {
		if event := next(t, events); event.Type == "item" && event.Item.State == model.ItemHave {
			if event.Item.Job != nil || len(event.Item.Files) == 0 {
				t.Errorf("the arrived item: %+v", event.Item)
			}
			break
		}
	}
	b.want(http.StatusOK, "POST", "/queue/pause", nil, nil)
	for {
		if event := next(t, events); event.Type == "status" && event.Status.Paused {
			break
		}
	}
}

func TestSlowBrowsersAreDropped(t *testing.T) {
	t.Parallel()
	h := newHub()
	slow, quick := h.join(), h.join()
	for range eventsBehind + 1 {
		h.send(Event{Type: "resync"}) // must never block
		<-quick
	}
	received := 0
	for range slow {
		received++
	}
	if received != eventsBehind || !h.streams[quick] || len(h.streams) != 1 {
		t.Errorf("the slow one got %d events; %d streams left", received, len(h.streams))
	}
	h.leave(slow) // its handler still does this
	h.close()
	if _, open := <-quick; open {
		t.Error("closing the hub left a stream open")
	}
	if _, open := <-h.join(); open {
		t.Error("a stream started on a closed hub")
	}
}
