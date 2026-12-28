package api

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/jclement/dlish/internal/picture"
)

func TestThumbnails(t *testing.T) {
	t.Parallel()
	jpeg := append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte("x"), 100)...)
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/good":
			w.Header().Set("Content-Type", "text/html") // a lie that must not be passed on
			_, _ = w.Write(jpeg)
		case "/moved":
			http.Redirect(w, r, "/good", http.StatusFound)
		case "/svg":
			w.Header().Set("Content-Type", "image/png")
			_, _ = io.WriteString(w, `<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`)
		case "/large":
			_, _ = w.Write(append(jpeg, make([]byte, picture.MaxBytes)...))
		case "/away":
			http.Redirect(w, r, "file:///etc/passwd", http.StatusFound)
		case "/private":
			http.Redirect(w, r, "http://10.0.0.1/", http.StatusFound) // the egress proxy refuses this
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()
	w := newWorld(t)
	b := w.signedIn()
	for name, want := range map[string]int{"good": 200, "moved": 200, "svg": 404, "large": 404, "away": 404, "private": 404, "gone": 404} {
		link := w.fake.Video("example.test", name, map[string]any{"thumbnail": site.URL + "/" + name})
		var found Lookup
		b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
		response := b.send("GET", "/thumbnails/"+found.ID, nil)
		content, err := io.ReadAll(response.Body)
		w.must(err)
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Errorf("%s: %d", name, response.StatusCode)
		}
		if want == 200 && (response.Header.Get("Content-Type") != "image/jpeg" || !bytes.Equal(content, jpeg) ||
			response.Header.Get("Content-Security-Policy") != "default-src 'none'; sandbox") {
			t.Errorf("%s: %v", name, response.Header)
		}
	}
}

// Once filed, the picture comes from the library, even when the site has lost it.
func TestThumbnailOfAFiledVideo(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var found Lookup
	var item Item
	link := w.fake.Video("example.test", "one", map[string]any{"thumbnail": "http://127.0.0.1:1/gone.jpg"})
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &item)
	b.untilHave(item.ID)
	response := b.send("GET", "/thumbnails/"+strconv.FormatInt(item.ID, 10), nil)
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "image/jpeg" {
		t.Errorf("%d %v", response.StatusCode, response.Header)
	}
}
