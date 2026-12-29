package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jclement/dlish/internal/egress"
	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/queue"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
	"github.com/jclement/dlish/internal/ytdlp/ytdlptest"
)

// ---- A world to test in ----

const testPassword = "correct horse"

// world is a whole dlish behind a test HTTP server, with a script in place of yt-dlp.
type world struct {
	t      *testing.T
	fake   *ytdlptest.Fake
	store  *store.Store
	server *Server
	http   *httptest.Server
	config string
	media  string
}

func newWorld(t *testing.T, change ...func(*Config)) *world {
	t.Helper()
	w := &world{t: t, fake: ytdlptest.New(t), config: t.TempDir(), media: t.TempDir()}
	var err error
	w.store, err = store.Open(t.Context(), filepath.Join(w.config, "dlish.db"), w.media)
	w.must(err)
	libraries, err := w.store.ListLibraries(t.Context())
	w.must(err)
	for _, library := range libraries {
		w.must(filing.InitLibrary(library.Path))
	}
	w.must(w.store.SetSetting(t.Context(), queue.SettingAutoUpdate, "false")) // it would need the internet
	proxy, err := egress.Start([]netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")})
	w.must(err)
	versions, err := updater.Open(t.Context(), updater.Config{
		Dir: filepath.Join(w.config, "yt-dlp"), FloorBin: w.fake.Bin("2026.01.01"), ProxyURL: proxy.URL()})
	w.must(err)
	jobs, err := queue.New(t.Context(), queue.Config{Store: w.store, Versions: versions,
		Runner: ytdlp.Runner{ProxyURL: proxy.URL()}, Gap: func() time.Duration { return time.Millisecond }})
	w.must(err)
	cfg := Config{Store: w.store, Queue: jobs, Versions: versions, Proxy: proxy, ConfigDir: w.config, Version: "test",
		Web: fstest.MapFS{
			"index.html":           {Data: []byte("<title>dlish</title>")},
			"assets/app-1.js":      {Data: []byte("app")},
			"manifest.webmanifest": {Data: []byte("{}")},
		}}
	for _, change := range change {
		change(&cfg)
	}
	w.server, err = New(cfg)
	w.must(err)
	w.http = httptest.NewServer(w.server.Handler())

	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{}, 2)
	go func() { _ = jobs.Run(ctx); stopped <- struct{}{} }()
	go func() { w.server.Run(ctx); stopped <- struct{}{} }()
	t.Cleanup(func() {
		stop()
		<-stopped
		<-stopped
		w.http.Close()
		_ = proxy.Close()
		_ = w.store.Close()
	})
	return w
}

func (w *world) must(err error) {
	w.t.Helper()
	if err != nil {
		w.t.Fatal(err)
	}
}

// browser keeps cookies, as a person's would.
type browser struct {
	w      *world
	client *http.Client
}

func (w *world) browser() *browser {
	jar, err := cookiejar.New(nil)
	w.must(err)
	return &browser{w, &http.Client{Jar: jar}}
}

// signedIn creates the account and returns the browser that did.
func (w *world) signedIn() *browser {
	w.t.Helper()
	b := w.browser()
	b.want(http.StatusOK, "POST", "/setup", Credentials{"sam", testPassword}, nil)
	return b
}

// want sends a request, checks the status, and reads "data" into data and returns "error".
func (b *browser) want(status int, method, path string, body, data any) Error {
	b.w.t.Helper()
	response := b.send(method, path, body)
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(response.Body)
	b.w.must(err)
	if response.StatusCode != status {
		b.w.t.Fatalf("%s %s answered %d, want %d: %s", method, path, response.StatusCode, status, content)
	}
	var envelope struct {
		Data  json.RawMessage
		Error Error
	}
	if err := json.Unmarshal(content, &envelope); err != nil {
		b.w.t.Fatalf("%s %s answered %q", method, path, content)
	}
	if data != nil {
		b.w.must(json.Unmarshal(envelope.Data, data))
	}
	return envelope.Error
}

func (b *browser) send(method, path string, body any) *http.Response {
	b.w.t.Helper()
	kind := "application/json"
	var content io.Reader
	if text, ok := body.(string); ok {
		kind, content = "text/plain", strings.NewReader(text)
	} else if body != nil {
		encoded, err := json.Marshal(body)
		b.w.must(err)
		content = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(b.w.t.Context(), method, b.w.http.URL+prefix+path, content)
	b.w.must(err)
	if method != "GET" {
		request.Header.Set("Content-Type", kind)
	}
	response, err := b.client.Do(request)
	b.w.must(err)
	return response
}

// untilHave waits for a video to be in its library.
func (b *browser) untilHave(id int64) Item {
	b.w.t.Helper()
	var item Item
	for deadline := time.Now().Add(15 * time.Second); item.State != model.ItemHave; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			b.w.t.Fatalf("the item is still %s: %+v; yt-dlp ran: %q", item.State, item.Job, b.w.fake.Log())
		}
		b.want(http.StatusOK, "GET", "/items/"+strconv.FormatInt(id, 10), nil, &item)
	}
	return item
}

// ---- From a link to a file ----

func TestFromLinkToFile(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	link := w.fake.Video("example.test", "one", nil)

	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	if found.Media == nil || found.Media.Title != "Video one" || found.Destination == nil || found.Existing != nil {
		t.Fatalf("lookup: %+v", found)
	}
	rules, err := w.store.ListRules(t.Context())
	w.must(err)
	if len(found.Decision.Verdicts) != len(rules) || found.Decision.Text == "" {
		t.Errorf("decision: %+v", found.Decision)
	}
	var item Item
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &item)
	if item.LibraryID != found.Decision.LibraryID || item.RouteReason != found.Decision.Text {
		t.Errorf("filed under other rules than shown: %+v", item)
	}
	item = b.untilHave(item.ID)

	target := filepath.Join(append(append([]string{found.Destination.Root}, found.Destination.Folders...), found.Destination.FileName)...)
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "video one" {
		t.Errorf("at the promised place: %q, %v", content, err)
	}
	if !slices.ContainsFunc(item.Files, func(file File) bool { return file.Path == target && file.Kind == "media" }) {
		t.Errorf("files: %+v", item.Files)
	}
	for _, file := range item.Files {
		if _, err := os.Stat(file.Path); err != nil {
			t.Error(err)
		}
	}

	var home Home
	b.want(http.StatusOK, "GET", "/home", nil, &home)
	if len(home.Arrived) != 1 || len(home.Downloading)+len(home.Waiting)+len(home.NeedsYou) != 0 {
		t.Errorf("home: %+v", home)
	}
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	if found.Existing == nil || found.Existing.ID != item.ID {
		t.Errorf("existing: %+v", found.Existing)
	}
	if failed := b.want(http.StatusConflict, "POST", "/items", AddRequest{LookupID: found.ID, Again: true}, nil); failed.Code != codeConflict {
		t.Errorf("adding it again: %+v", failed)
	}
	if w.fake.Count("probe") != 1 {
		t.Errorf("the site was asked %d times", w.fake.Count("probe"))
	}

	// Gone from the disk: dlish notices, and fetches it only when told to.
	w.must(os.Remove(target))
	b.want(http.StatusConflict, "POST", "/items", AddRequest{LookupID: found.ID}, nil)
	b.want(http.StatusOK, "GET", "/items/"+strconv.FormatInt(item.ID, 10), nil, &item)
	if item.State != model.ItemMissing {
		t.Errorf("after its file vanished, the item is %s", item.State)
	}
}

func TestPreviewOfAnotherLibrary(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	var found, moved Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: w.fake.Video("example.test", "one", nil)}, &found)
	var libraries []Library
	b.want(http.StatusOK, "GET", "/libraries", nil, &libraries)
	other := libraries[slices.IndexFunc(libraries, func(l Library) bool { return l.ID != found.Decision.LibraryID })]
	b.want(http.StatusOK, "POST", "/lookup/"+found.ID+"/preview", PreviewRequest{LibraryID: other.ID}, &moved)
	if !moved.Decision.Overridden || moved.Destination.Root != other.Path || moved.ID != found.ID {
		t.Errorf("preview: %+v", moved)
	}
	b.want(http.StatusOK, "POST", "/lookup/"+found.ID+"/preview", PreviewRequest{}, &moved)
	if moved.Decision.Overridden || moved.Decision.LibraryID != found.Decision.LibraryID {
		t.Errorf("back to the rules: %+v", moved.Decision)
	}
	b.want(http.StatusBadRequest, "POST", "/lookup/"+found.ID+"/preview", PreviewRequest{LibraryID: 999}, nil)
	b.want(http.StatusNotFound, "POST", "/lookup/nothing/preview", PreviewRequest{}, nil)
}

func TestLinksThatCannotBeAdded(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	for _, bad := range []string{"", "ftp://example.test/one", "file:///etc/passwd", "https://user:secret@example.test/one"} {
		if failed := b.want(http.StatusBadRequest, "POST", "/lookup", LookupRequest{URL: bad}, nil); strings.Contains(failed.Message, "secret") {
			t.Errorf("%q: %+v", bad, failed)
		}
	}
	failed := b.want(http.StatusUnprocessableEntity, "POST", "/lookup", LookupRequest{URL: "https://example.test/page"}, nil)
	if failed.Code != codeLookupFailed || failed.Class != model.ErrUnsupported || failed.Detail == "" {
		t.Errorf("not a video: %+v", failed)
	}

	var found Lookup
	list := w.fake.Video("example.test", "list", map[string]any{"_type": "playlist", "title": "A list", "entries": []any{
		map[string]any{"_type": "url", "id": "1", "url": "https://example.test/1", "title": "First"},
		map[string]any{"_type": "url", "id": "2", "url": "https://example.test/2"}}})
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: list}, &found)
	if found.Listing == nil || found.Listing.Count != 2 || found.Media != nil || found.Destination == nil || found.Decision.LibraryID == 0 {
		t.Errorf("listing: %+v", found)
	}
	if failed := b.want(http.StatusBadRequest, "POST", "/items", AddRequest{LookupID: found.ID}, nil); !strings.Contains(failed.Message, "as a show") {
		t.Errorf("adding a listing: %+v", failed)
	}
	live := w.fake.Video("example.test", "live", map[string]any{"live_status": "is_live"})
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: live}, &found)
	if failed := b.want(http.StatusBadRequest, "POST", "/items", AddRequest{LookupID: found.ID}, nil); !strings.Contains(failed.Message, "Choose Record") {
		t.Errorf("adding a live stream: %+v", failed)
	}
	upcoming := w.fake.Video("example.test", "premiere", map[string]any{"live_status": "is_upcoming", "release_timestamp": time.Now().Add(time.Hour).Unix()})
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: upcoming}, &found)
	var scheduled Item
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID, Record: true}, &scheduled)
	if scheduled.Job == nil || scheduled.Job.Kind != "recording" || scheduled.Media.StartsAt == nil || !strings.Contains(found.Destination.Root, "shows") {
		t.Fatalf("scheduled: %+v, %+v", scheduled, found.Destination)
	}
}

func TestStuckJob(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	link := w.fake.Video("example.test", "one", nil)
	w.fake.OnDownload("one", `[ -f "$D/open" ] || fail "Private video"`)
	var found Lookup
	var item Item
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID}, &item)
	var home Home
	for deadline := time.Now().Add(10 * time.Second); len(home.NeedsYou) == 0 && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		b.want(http.StatusOK, "GET", "/home", nil, &home)
	}
	if len(home.NeedsYou) != 1 || home.NeedsYou[0].Job.Class != model.ErrUnavailable || home.NeedsYou[0].Job.Error == "" {
		t.Fatalf("home: %+v", home)
	}
	job := "/jobs/" + strconv.FormatInt(home.NeedsYou[0].Job.ID, 10)
	w.fake.Touch("open")
	b.want(http.StatusOK, "POST", job+"/retry", nil, &item)
	b.untilHave(item.ID)
	b.want(http.StatusNotFound, "POST", job+"/cancel", nil, nil)
	b.want(http.StatusNotFound, "POST", "/jobs/x/cancel", nil, nil)
}

func TestSearch(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	b := w.signedIn()
	for i := range itemsPerPage + 3 {
		_, _, err := w.store.AddItem(t.Context(), model.Media{Extractor: "fake", ID: strconv.Itoa(i), Title: "Film " + strconv.Itoa(i)}, store.Route{LibraryID: 1})
		w.must(err)
	}
	response := b.send("GET", "/items?q=film&state=wanted,have&library=1&page=2", nil)
	defer func() { _ = response.Body.Close() }()
	var page struct {
		Data []Item
		Meta Meta
	}
	w.must(json.NewDecoder(response.Body).Decode(&page))
	if len(page.Data) != 3 || page.Meta != (Meta{Total: itemsPerPage + 3, Page: 2, PerPage: itemsPerPage}) {
		t.Errorf("%d items, %+v", len(page.Data), page.Meta)
	}
	b.want(http.StatusBadRequest, "GET", "/items?page=0", nil, nil)
}

// ---- What every request goes through ----

func TestHeadersAndWebApp(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	manifest, err := http.Get(w.http.URL + "/manifest.webmanifest")
	w.must(err)
	_ = manifest.Body.Close()
	if got := manifest.Header.Get("Content-Type"); got != "application/manifest+json" {
		t.Errorf("manifest content type %q", got)
	}
	for path, want := range map[string]struct {
		status      int
		body, cache string
	}{
		"/":                {200, "<title>dlish</title>", "no-cache"},
		"/index.html":      {200, "<title>dlish</title>", "no-cache"},
		"/library/3":       {200, "<title>dlish</title>", "no-cache"},
		"/assets/app-1.js": {200, "app", "public, max-age=31536000, immutable"},
		"/assets/gone.js":  {404, "", ""},
		"/api/v1/nothing":  {404, "", ""},
		"/../dlish.db":     {200, "<title>dlish</title>", "no-cache"},
	} {
		response, err := http.Get(w.http.URL + path)
		w.must(err)
		content, err := io.ReadAll(response.Body)
		w.must(err)
		_ = response.Body.Close()
		if response.StatusCode != want.status || want.body != "" && string(content) != want.body || want.cache != "" && response.Header.Get("Cache-Control") != want.cache {
			t.Errorf("%s: %d %q %q", path, response.StatusCode, content, response.Header.Get("Cache-Control"))
		}
		policy := response.Header.Get("Content-Security-Policy")
		if !strings.HasPrefix(policy, "default-src 'none'") || strings.Contains(policy, "unsafe") || response.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: headers %v", path, response.Header)
		}
	}
}

func TestBodyLimit(t *testing.T) {
	t.Parallel()
	b := newWorld(t).browser()
	b.want(http.StatusRequestEntityTooLarge, "POST", "/session", Credentials{Username: strings.Repeat("x", maxBody)}, nil)
	b.want(http.StatusBadRequest, "POST", "/session", []int{1}, nil)
}

func TestRecordingDiscard(t *testing.T) {
	w := newWorld(t)
	b := w.signedIn()
	link := w.fake.Video("example.test", "live", map[string]any{"live_status": "is_upcoming", "release_timestamp": time.Now().Add(time.Hour).Unix()})
	var found Lookup
	b.want(http.StatusOK, "POST", "/lookup", LookupRequest{URL: link}, &found)
	var added Item
	b.want(http.StatusOK, "POST", "/items", AddRequest{LookupID: found.ID, Record: true}, &added)
	item, err := w.store.GetItem(t.Context(), added.ID)
	w.must(err)
	lib, err := w.store.GetLibrary(t.Context(), item.Route.LibraryID)
	w.must(err)
	dir, err := filing.PrepareStaging(lib, added.Job.ID, item.Media)
	w.must(err)
	parts := filepath.Join(dir, "tracks")
	w.must(os.Mkdir(parts, 0700))
	w.must(os.WriteFile(filepath.Join(parts, "formats"), []byte(`{"Video":"134","Audio":"140"}`), 0600))
	w.must(os.WriteFile(filepath.Join(parts, "media.f134.mp4.part"), []byte("film"), 0600))
	item.Media.Recording.HasParts = true
	item.Media.Recording.Until = time.Now().Add(time.Hour)
	w.must(w.store.UpdateItemMedia(t.Context(), item.ID, item.Media))
	var home Home
	b.want(http.StatusOK, "GET", "/home", nil, &home)
	if len(home.Waiting) != 1 || home.Waiting[0].Job.RecordedBytes != 4 {
		t.Fatal(home.Waiting)
	}
	v, err := w.server.newView(t.Context())
	w.must(err)
	j, err := w.store.GetJob(t.Context(), added.Job.ID)
	w.must(err)
	if shown := v.job(j, item); shown.Held != "" {
		t.Fatal(shown)
	}
	other := j
	other.ID++
	if shown := v.job(other, item); shown.Held != "Another recording is in progress. This one starts after it." {
		t.Fatal(shown)
	}
	v.health[lib.ID] = queue.LibraryHealth{Problem: "The disk is not answering."}
	if shown := v.job(j, item); shown.RecordedBytes != 0 || shown.Held == "" {
		t.Fatal(shown)
	}
	path := "/jobs/" + strconv.FormatInt(added.Job.ID, 10) + "/cancel"
	b.want(http.StatusBadRequest, "POST", path, nil, nil)
	b.want(http.StatusBadRequest, "POST", path+"?discard_bytes=3", nil, nil)
	b.want(http.StatusOK, "POST", path+"?discard_bytes=4", nil, nil)
}
