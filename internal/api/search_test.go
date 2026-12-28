package api

import (
	"context"
	"database/sql"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/indexer"
)

// readAll runs the indexer until every video was read, or for a moment if none can be.
func (w *watchable) readAll(limit time.Duration) (unread int) {
	w.t.Helper()
	w.readUntil(limit, func() bool {
		var found WatchFound
		w.b.want(http.StatusOK, "GET", "/watch/search?q=", nil, &found)
		unread = found.Unread
		return unread == 0
	})
	return unread
}

func (w *watchable) readUntil(limit time.Duration, ready func() bool) bool {
	w.t.Helper()
	ctx, cancel := context.WithTimeout(w.t.Context(), limit)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		indexer.New(w.store, w.tools).Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	for !ready() {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
	return true
}

func TestSearchWhatIsSaid(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	marker := filepath.Join(filepath.Dir(filepath.Dir(w.path)), ".dlish-library")
	for _, err := os.Stat(marker); err != nil; _, err = os.Stat(marker) {
		marker = filepath.Join(filepath.Dir(filepath.Dir(marker)), ".dlish-library")
		if len(marker) < len(w.media) {
			t.Fatal("the library has no marker")
		}
	}

	// While the disk is away the video stays unread, and is not taken for one that says nothing.
	w.must(os.Rename(marker, marker+".away"))
	if unread := w.readAll(300 * time.Millisecond); unread != 1 {
		t.Fatalf("%d videos unread without the disk, want 1", unread)
	}
	w.must(os.Rename(marker+".away", marker))
	if unread := w.readAll(20 * time.Second); unread != 0 {
		t.Fatalf("%d videos unread, want 0", unread)
	}

	var found WatchFound
	w.b.want(http.StatusOK, "GET", "/watch/search?q=hello", nil, &found)
	if len(found.Videos) != 1 || len(found.Videos[0].Moments) != 1 {
		t.Fatalf("found %+v", found)
	}
	want := Moment{Kind: "subtitle", StartSeconds: 1, Text: []TextPart{{Text: "Hello", IsMatch: true}}}
	if got := found.Videos[0].Moments[0]; !reflect.DeepEqual(got, want) {
		t.Errorf("the line is %+v, want %+v", got, want)
	}
	w.b.want(http.StatusBadRequest, "GET", "/watch/search?q="+strings.Repeat("a", maxSearchLength+1), nil, nil)
}

func TestSearchPastADamagedVideo(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	w.must(os.WriteFile(w.path, []byte("not a video"), 0o600))
	if unread := w.readAll(20 * time.Second); unread != 0 {
		t.Fatalf("a damaged video is read again and again: %d unread", unread)
	}
	var found WatchFound
	w.b.want(http.StatusOK, "GET", "/watch/search?q=hello", nil, &found)
	if len(found.Videos) != 1 {
		t.Error("its subtitles should be found all the same")
	}
}

// A share that fails for a moment loses nothing, whether opening the file fails or reading it.
func TestSearchAfterADiskFault(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	db, err := sql.Open("sqlite", filepath.Join(w.config, "dlish.db"))
	w.must(err)
	defer func() { _ = db.Close() }()
	hurry := func() { // instead of waiting for the next try
		_, err := db.Exec("UPDATE passages_read SET next_at = 0 WHERE next_at IS NOT NULL")
		w.must(err)
	}

	// Saving the passages and scheduling a retry happen in one transaction.
	// Cancelling sooner can discard the subtitles along with the failed probe.
	waitForRetry := func() {
		t.Helper()
		if !w.readUntil(20*time.Second, func() bool {
			var scheduled bool
			w.must(db.QueryRow("SELECT EXISTS (SELECT 1 FROM passages_read WHERE next_at > 0)").Scan(&scheduled))
			return scheduled
		}) {
			t.Fatal("the indexer did not schedule a retry")
		}
		var found WatchFound
		w.b.want(http.StatusOK, "GET", "/watch/search?q=", nil, &found)
		if found.Unread != 1 {
			t.Fatalf("%d videos unread after a disk fault, want 1", found.Unread)
		}
	}
	folder := filepath.Dir(w.path)
	w.must(os.Rename(folder, folder+".away"))
	waitForRetry()
	w.must(os.Rename(folder+".away", folder))

	// ffprobe says that the disk failed. The subtitles are found all the same, and the video stays unread.
	hurry()
	good := w.tools.FFprobe
	w.tools.FFprobe = filepath.Join(t.TempDir(), "ffprobe")
	w.must(os.WriteFile(w.tools.FFprobe, []byte("#!/bin/sh\necho 'fd:: Input/output error' >&2\nexit 1\n"), 0o700))
	waitForRetry()
	var found WatchFound
	w.b.want(http.StatusOK, "GET", "/watch/search?q=hello", nil, &found)
	if len(found.Videos) != 1 {
		t.Error("its subtitles should be found meanwhile")
	}
	w.tools.FFprobe = good
	hurry()
	if unread := w.readAll(20 * time.Second); unread != 0 {
		t.Errorf("%d videos unread once the disk works, want 0", unread)
	}
}

func TestSearchesTakeTurns(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	for range searchesAtOnce {
		w.server.searches <- struct{}{}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, "GET", w.http.URL+prefix+"/watch/search?q=a", nil)
	w.must(err)
	if response, err := b.client.Do(request); err == nil {
		_ = response.Body.Close()
		t.Errorf("one search too many was answered with %d", response.StatusCode)
	}
	<-w.server.searches
	b.want(http.StatusOK, "GET", "/watch/search?q=a", nil, nil)
	b.want(http.StatusOK, "GET", "/watch/search?q="+strings.Repeat("%E6%97%A5", 100), nil, nil) // as many as the page lets one type
}
