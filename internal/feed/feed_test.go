package feed

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	channel = "UCaaaaaaaaaaaaaaaaaaaaaa"
	sample  = `<?xml version="1.0" encoding="UTF-8"?>
<feed xmlns:yt="http://www.youtube.com/xml/schemas/2015" xmlns:media="http://search.yahoo.com/mrss/" xmlns="http://www.w3.org/2005/Atom">
 <title>A channel</title><published>2008-05-29T10:18:59+00:00</published>
 <entry><id>yt:video:aaaaaaaaaa1</id><yt:videoId>aaaaaaaaaa1</yt:videoId><title>Salt &amp; steam</title>
  <link rel="alternate" href="https://www.youtube.com/shorts/aaaaaaaaaa1"/>
  <published>2026-11-24T17:49:58+00:00</published><media:group><media:title>Another title</media:title></media:group></entry>
 <entry><yt:videoId>../../evil</yt:videoId><title>Not an ID</title><published>2026-11-24T17:49:58+00:00</published></entry>
</feed>`
)

// serve plays both the proxy and YouTube: a proxy gets a plain http request whole.
func serve(t *testing.T, status int, body string) *Reader {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host != "feeds.test" || r.URL.Query().Get("channel_id") != channel {
			t.Errorf("asked for %s", r.URL)
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	reader, err := New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	reader.address = "http://feeds.test/?channel_id="
	return reader
}

func TestRead(t *testing.T) {
	entries, err := serve(t, http.StatusOK, sample).Read(t.Context(), channel)
	if err != nil || len(entries) != 1 {
		t.Fatalf("got %+v, %v", entries, err)
	}
	got := entries[0]
	if got.Key() != "youtube aaaaaaaaaa1" || got.Title != "Salt & steam" || !got.IsShort || got.URL != "https://www.youtube.com/watch?v=aaaaaaaaaa1" ||
		!got.PublishedAt.Equal(time.Date(2026, 11, 24, 17, 49, 58, 0, time.UTC)) {
		t.Errorf("got %+v", got)
	}
}

func TestReadFails(t *testing.T) {
	for name, tc := range map[string]struct {
		status     int
		body, want string
	}{
		"limited":    {http.StatusTooManyRequests, "", ErrLimited.Error()},
		"gone":       {http.StatusNotFound, "", "404"},
		"not a feed": {http.StatusOK, "<html><body>Before you continue</body></html>", "reading a feed"},
		"cut short":  {http.StatusOK, sample[:400], "reading a feed"},
	} {
		if entries, err := serve(t, tc.status, tc.body).Read(t.Context(), channel); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, %v", name, entries, err)
		}
	}
	if _, err := (&Reader{}).Read(t.Context(), "UC/../x"); err == nil {
		t.Error("accepted a bad channel ID")
	}
}
