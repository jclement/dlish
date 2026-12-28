package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// untilIdle waits until a video has no job any more, and returns it.
func (b *browser) untilIdle(id int64) (item Item) {
	b.w.t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		item = Item{}
		b.want(http.StatusOK, "GET", fmt.Sprintf("/items/%d", id), nil, &item)
		if item.Job == nil {
			return item
		}
		if time.Now().After(deadline) {
			b.w.t.Fatalf("still %+v", item.Job)
		}
	}
}

// The player and the search know them as soon as they are there.
func TestSubtitlesReachThePlayerAndTheSearch(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	if unread := w.readAll(20 * time.Second); unread != 0 {
		t.Fatalf("%d unread", unread)
	}
	// While only searches are held back, a waiting one says until when.
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	if err := w.store.PauseSubtitles(t.Context(), "example.test", until); err != nil {
		t.Fatal(err)
	}
	w.fake.OnSubs("one", `printf '1\n00:00:03,000 --> 00:00:04,000\nBonjour dirigeable\n' > media.fr.srt`)
	var item Item
	w.b.want(http.StatusOK, "POST", w.base+"/subtitles", SubtitlesRequest{Languages: []string{"fr", "de"}}, &item)
	if item.State != "have" || item.Job == nil || item.Job.Kind != "subtitles" {
		t.Errorf("asked: %+v", item)
	}
	if item.Job == nil || item.Job.RunAfter == nil || !item.Job.RunAfter.Equal(until) {
		t.Fatalf("it does not say that it waits until %s: %+v", until, item.Job)
	}
	w.b.want(http.StatusOK, "POST", fmt.Sprintf("/jobs/%d/retry", item.Job.ID), nil, nil)
	if item = w.b.untilIdle(w.id); item.State != "have" || item.NoSubtitles != nil || !slices.Equal(item.LostSubtitles, []string{"de"}) {
		t.Errorf("the video: %+v", item)
	}
	var play Playback
	w.b.want(http.StatusOK, "GET", w.base+"/playback", nil, &play)
	if len(play.Captions) != 2 {
		t.Errorf("captions: %+v", play.Captions)
	}
	if unread := w.readAll(20 * time.Second); unread != 0 {
		t.Fatalf("%d unread", unread)
	}
	for _, word := range []string{"dirigeable", "hello"} {
		var found WatchFound
		w.b.want(http.StatusOK, "GET", "/watch/search?q="+word, nil, &found)
		if len(found.Videos) != 1 || len(found.Videos[0].Moments) != 1 {
			t.Errorf("%s: found %+v", word, found)
		}
	}
}

func TestAskForManySubtitles(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	path, got := b.subscribeTo("one", "two")
	library := fmt.Sprintf("/libraries/%d", got.LibraryID)
	w.fake.OnSubs("one", "echo words > media.en.srt")
	wishes := SubtitlesRequest{Languages: []string{"en"}}
	var asked AskedSubtitles
	b.want(http.StatusOK, "POST", path+"/subtitles", wishes, &asked)
	if asked != (AskedSubtitles{QueuedCount: 2}) {
		t.Errorf("asked %+v", asked)
	}
	for _, item := range got.Latest {
		done := b.untilIdle(item.ID)
		if hasNone := strings.HasSuffix(done.Media.Title, "two"); (len(done.NoSubtitles) == 1) != hasNone {
			t.Errorf("%s: %+v", done.Media.Title, done)
		}
	}
	for _, all := range []string{path, library} {
		b.want(http.StatusOK, "POST", all+"/subtitles", wishes, &asked)
		if asked != (AskedSubtitles{KnownCount: 1}) {
			t.Errorf("%s again: %+v", all, asked)
		}
	}
	// What cannot be asked for says why.
	for _, all := range []string{path, library, fmt.Sprintf("/items/%d", got.Latest[0].ID)} {
		for _, bad := range []SubtitlesRequest{{}, {Languages: []string{"--exec"}}} {
			if refused := b.want(http.StatusBadRequest, "POST", all+"/subtitles", bad, nil); refused.Message == "" {
				t.Errorf("%s: %+v", all, refused)
			}
		}
	}
	for _, missing := range []string{"/items/999", "/subscriptions/999", "/libraries/999"} {
		b.want(http.StatusNotFound, "POST", missing+"/subtitles", wishes, nil)
	}
}
