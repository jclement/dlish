package api

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/playback"
)

// watchable is a world with one video on disk that the real ffmpeg can read.
type watchable struct {
	*world
	b     *browser
	id    int64
	base  string // of the video's addresses
	path  string // of the file
	tools playback.Tools
}

func newWatchable(t *testing.T) *watchable {
	t.Helper()
	var tools playback.Tools
	for name, path := range map[string]*string{"ffmpeg": &tools.FFmpeg, "ffprobe": &tools.FFprobe} {
		found, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not installed", name)
		}
		*path = found
	}
	w := newWorld(t, func(cfg *Config) { cfg.Player = tools })
	w.fake.OnDownload("one", `printf '1\n00:00:01,000 --> 00:00:02,000\n<b>Hello</b> <script>\n' > media.en.srt`)
	b := w.signedIn()
	var found Lookup
	var item Item
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.Video("example.test", "one", nil)}, &found)
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &item)
	item = b.untilHave(item.ID)
	watch := &watchable{tools: tools, world: w, b: b, id: item.ID, base: "/items/" + strconv.FormatInt(item.ID, 10)}
	for _, file := range item.Files {
		if file.Kind == "media" {
			watch.path = file.Path
		}
	}
	// The fake's video is only a word. Put a real one in its place.
	said, err := exec.Command(tools.FFmpeg, "-v", "error", "-y", "-f", "lavfi", "-i", "testsrc=size=160x90:rate=10:duration=12",
		"-f", "lavfi", "-i", "sine=duration=12", "-g", "50", "-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac",
		"-f", "matroska", watch.path).CombinedOutput()
	if err != nil {
		t.Fatalf("making a video: %v: %s", err, said)
	}
	return watch
}

// get returns an answer that is not JSON.
func (w *watchable) get(status int, path string, headers ...string) (string, http.Header) {
	w.t.Helper()
	request, err := http.NewRequestWithContext(w.t.Context(), "GET", w.http.URL+prefix+path, nil)
	w.must(err)
	for i := 0; i < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := w.b.client.Do(request)
	w.must(err)
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	w.must(err)
	if response.StatusCode != status {
		w.t.Fatalf("GET %s answered %d, want %d: %.300s", path, response.StatusCode, status, content)
	}
	return string(content), response.Header
}

func TestBrowseAndPlay(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	var front WatchFront
	w.b.want(http.StatusOK, "GET", "/watch", nil, &front)
	if len(front.Newest) != 1 || front.Newest[0].ItemID != w.id || len(front.Started) != 0 {
		t.Errorf("the front: %+v", front)
	}
	var play Playback
	w.b.want(http.StatusOK, "GET", w.base+"/playback", nil, &play)
	if len(play.Ways) != 3 || play.Ways[0].Kind != wayFile || play.Ways[1].Kind != wayRemux || play.Ways[2].Kind != wayConvert ||
		play.Video.DurationSeconds != 12 || play.Width != 160 || play.IsAudio {
		t.Fatalf("playback: %+v", play)
	}

	// The file, whole and in part.
	want, err := os.ReadFile(w.path)
	w.must(err)
	content, header := w.get(http.StatusOK, w.base+"/file")
	if content != string(want) || header.Get("Content-Type") != "video/x-matroska" || header.Get("Accept-Ranges") != "bytes" ||
		header.Get("Content-Security-Policy") != "default-src 'none'; sandbox" {
		t.Errorf("the file: %d bytes, %v", len(content), header)
	}
	if part, _ := w.get(http.StatusPartialContent, w.base+"/file", "Range", "bytes=100-199", "If-Range", header.Get("ETag")); part != string(want[100:200]) {
		t.Errorf("a part of the file is %d bytes", len(part))
	}
	w.get(http.StatusRequestedRangeNotSatisfiable, w.base+"/file", "Range", "bytes=99999999-")

	// Both kinds of pieces.
	convert := w.base + "/convert/viewer-one"
	for _, base := range []string{w.base + "/remux", convert} {
		list, _ := w.get(http.StatusOK, base+"/index.m3u8?at=9")
		if !strings.Contains(list, "\n2.m4s\n") {
			t.Errorf("%s lists %s", base, list)
		}
		if head, _ := w.get(http.StatusOK, base+"/header.mp4?from=2"); !strings.Contains(head[:12], "ftyp") {
			t.Errorf("%s: the header is %q", base, head[:12])
		}
		if piece, header := w.get(http.StatusOK, base+"/1.m4s"); !strings.Contains(piece[:12], "moof") || header.Get("Content-Type") != "video/mp4" {
			t.Errorf("%s: a piece is %q, %v", base, piece[:12], header)
		}
		w.get(http.StatusOK, base+"/header.mp4?from=9999999")
		w.get(http.StatusNotFound, base+"/99.m4s")
		w.get(http.StatusNotFound, base+"/other")
	}
	w.get(http.StatusNotFound, w.base+"/convert/x/0.m4s") // not a viewer's name
	w.b.want(http.StatusOK, "DELETE", convert, nil, nil)

	// Captions are text, whatever they hold.
	if len(play.Captions) != 1 || play.Captions[0].Language != "en" {
		t.Fatalf("captions: %+v", play.Captions)
	}
	text, header := w.get(http.StatusOK, strings.TrimPrefix(play.Captions[0].URL, prefix))
	if !strings.HasPrefix(text, "WEBVTT") || !strings.Contains(text, "\nHello\n") || header.Get("Content-Type") != "text/vtt; charset=utf-8" {
		t.Errorf("captions: %q %v", text, header)
	}
	w.get(http.StatusNotFound, w.base+"/captions/"+filepath.Base(w.path))
	w.get(http.StatusNotFound, w.base+"/captions/..%2F..%2Fdlish.db")
}

func TestProgressAndMarks(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	var saved ProgressSaved
	w.b.want(http.StatusOK, "PUT", w.base+"/progress", ProgressReport{PositionSeconds: 30, DurationSeconds: 60}, &saved)
	var front WatchFront
	w.b.want(http.StatusOK, "GET", "/watch", nil, &front)
	if saved.Watched || len(front.Started) != 1 || front.Started[0].PositionSeconds != 30 {
		t.Errorf("begun: %+v, %+v", saved, front.Started)
	}
	w.b.want(http.StatusOK, "PUT", w.base+"/progress", ProgressReport{PositionSeconds: 55, DurationSeconds: 60}, &saved)
	if !saved.Watched {
		t.Error("the end does not count as watched")
	}
	w.b.want(http.StatusOK, "PUT", "/watch/watched", WatchedMark{ItemIDs: []int64{w.id}}, nil)
	var cards []WatchCard
	w.b.want(http.StatusOK, "GET", "/watch/cards?unwatched=true&sort=title", nil, &cards)
	if len(cards) != 1 || cards[0].Watched {
		t.Errorf("after unmarking: %+v", cards)
	}

	w.b.want(http.StatusBadRequest, "PUT", w.base+"/progress", ProgressReport{PositionSeconds: -1}, nil)
	w.b.want(http.StatusNotFound, "PUT", "/items/999/progress", ProgressReport{PositionSeconds: 1}, nil)
	w.b.want(http.StatusBadRequest, "PUT", "/watch/watched", WatchedMark{}, nil)
	w.b.want(http.StatusBadRequest, "GET", "/watch/cards?sort=random", nil, nil)
	w.b.want(http.StatusBadRequest, "GET", "/watch/cards?page=0", nil, nil)
	w.b.want(http.StatusNotFound, "GET", "/shows?library=1&key=none", nil, nil)
}

// A library that goes away in mid-play gives a sentence about its disk, not about the video.
func TestPlayingWithoutTheFile(t *testing.T) {
	t.Parallel()
	w := newWatchable(t)
	w.get(http.StatusOK, w.base+"/file")
	media, err := os.ReadFile(w.path)
	w.must(err)

	w.must(os.WriteFile(w.path, []byte("not a video"), 0o600))
	if failed := w.b.want(http.StatusConflict, "GET", w.base+"/playback", nil, nil); !strings.Contains(failed.Message, "damaged") {
		t.Errorf("damaged: %s", failed.Message)
	}
	// A link that leads out of the library is not followed.
	outside := filepath.Join(t.TempDir(), "outside.mkv")
	w.must(os.WriteFile(outside, media, 0o600))
	w.must(os.Remove(w.path))
	w.must(os.Symlink(outside, w.path))
	w.b.want(http.StatusConflict, "GET", w.base+"/playback", nil, nil)
	w.get(http.StatusConflict, w.base+"/file")

	w.must(os.Remove(w.path))
	if failed := w.b.want(http.StatusNotFound, "GET", w.base+"/playback", nil, nil); !strings.Contains(failed.Message, "no longer where") {
		t.Errorf("deleted: %s", failed.Message)
	}
	libraries, err := w.store.ListLibraries(t.Context())
	w.must(err)
	for _, library := range libraries {
		w.must(os.Remove(filepath.Join(library.Path, ".dlish-library")))
	}
	if failed := w.b.want(http.StatusConflict, "GET", w.base+"/file", nil, nil); !strings.Contains(failed.Message, "mounted") {
		t.Errorf("not mounted: %s", failed.Message)
	}
	if item, err := w.store.GetItem(t.Context(), w.id); err != nil || item.State != model.ItemHave {
		t.Errorf("trying to play changed the video: %+v, %v", item, err)
	}
}

func TestSortingAPI(t *testing.T) {
	w := newWatchable(t)
	w.browser().want(http.StatusUnauthorized, "GET", "/groups", nil, nil)
	w.browser().want(http.StatusUnauthorized, "PUT", "/watch/sort", SortRequest{}, nil)
	var g VideoGroup
	b := w.b
	b.want(200, "POST", "/groups", VideoGroup{Name: "Later"}, &g)
	path := "/groups/" + strconv.FormatInt(g.ID, 10)
	b.want(200, "PUT", path, VideoGroup{Name: "Soon"}, &g)
	b.want(200, "PUT", "/groups/order", RuleOrder{IDs: []int64{g.ID}}, nil)
	yes := true
	b.want(400, "PUT", "/watch/sort", SortRequest{Scope: &DeleteScope{SubscriptionIDs: []int64{1}}, Archived: &yes}, nil)
	b.want(400, "PUT", "/watch/sort", SortRequest{Scope: &DeleteScope{}, GroupID: &g.ID}, nil)
	req := SortRequest{Scope: &DeleteScope{ItemIDs: []int64{w.id}}, GroupID: &g.ID, Watched: &yes}
	var undo SortRequest
	b.want(200, "PUT", "/watch/sort", req, &undo)
	var groups VideoGroups
	b.want(200, "GET", "/groups", nil, &groups)
	if len(groups.Groups) != 1 || groups.Groups[0].Name != "Soon" || groups.Groups[0].Unwatched != 0 || groups.Groups[0].Count != 1 {
		t.Fatal(groups)
	}
	var cards []WatchCard
	b.want(200, "GET", "/watch/cards?watched=yes&group="+strconv.FormatInt(g.ID, 10), nil, &cards)
	if len(cards) != 1 || cards[0].GroupID != g.ID {
		t.Fatal(cards)
	}
	b.want(200, "PUT", "/watch/sort", undo, nil)
	b.want(200, "DELETE", path, nil, nil)
	b.want(404, "PUT", "/watch/sort", req, nil)
	b.want(200, "GET", "/watch/cards?group=none&watched=no", nil, &cards)
	if len(cards) != 1 || cards[0].Watched {
		t.Fatal(cards)
	}
}
