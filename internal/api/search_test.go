package api

import (
	"context"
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
	ctx, cancel := context.WithTimeout(w.t.Context(), limit)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		indexer.New(w.store, w.tools).Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	for {
		var found WatchFound
		w.b.want(http.StatusOK, "GET", "/watch/search?q=", nil, &found)
		if found.Unread == 0 || ctx.Err() != nil {
			return found.Unread
		}
		time.Sleep(20 * time.Millisecond)
	}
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
