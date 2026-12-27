package ytdlp

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const (
	testProxy = "http://dlish:hunter2@127.0.0.1:1"
	testLink  = "https://example.test/v"
)

// fakeRunner stands a shell script in for yt-dlp.
func fakeRunner(t *testing.T, script string) Runner {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "yt-dlp")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+script), 0o755); err != nil {
		t.Fatal(err)
	}
	return Runner{Bin: bin, ProxyURL: testProxy, grace: 300 * time.Millisecond}
}

func wantClass(t *testing.T, err error, class model.ErrorClass) *Error {
	t.Helper()
	var failed *Error
	if !errors.As(err, &failed) {
		t.Fatalf("got %v, want an *Error of class %s", err, class)
	}
	if failed.Class != class {
		t.Fatalf("class %s (%s), want %s", failed.Class, failed.Raw, class)
	}
	return failed
}

func TestRunIsIsolated(t *testing.T) {
	t.Setenv("DLISH_SECRET", "leak")
	t.Setenv("PYTHONPATH", "/leak")
	cookies := filepath.Join(t.TempDir(), "jar")
	if err := os.WriteFile(cookies, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	runner := fakeRunner(t, `
env > "`+out+`/env"; cat > "`+out+`/stdin"; echo "$@" > "`+out+`/args"; pwd > "`+out+`/pwd"
while [ $# -gt 0 ]; do [ "$1" = --cookies ] && { cat "$2" > "`+out+`/jar"; echo changed > "$2"; }; shift; done
echo '{"id": "1", "url": "https://cdn.test/1.mp4"}'`)
	if _, err := runner.ProbeWithCookies(t.Context(), testLink, cookies); err != nil {
		t.Fatal(err)
	}
	read := func(path string) string {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(data))
	}
	if env := read(out + "/env"); strings.Contains(env, "leak") || !strings.Contains(env, "http_proxy="+testProxy) {
		t.Errorf("environment: %s", env)
	}
	if got := read(out + "/stdin"); got != `--proxy "`+testProxy+`"` {
		t.Errorf("standard input: %q", got)
	}
	if args := read(out + "/args"); strings.Contains(args, "hunter2") || !strings.HasSuffix(args, "-- "+testLink) {
		t.Errorf("arguments: %q", args)
	}
	if read(out+"/jar") != "original" || read(cookies) != "original" {
		t.Error("yt-dlp did not get its own copy of the cookies")
	}
	if _, err := os.Stat(read(out + "/pwd")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the scratch folder is still there: %v", err)
	}
}

func TestNeverRunsWithoutProxy(t *testing.T) {
	runner := fakeRunner(t, `echo '{"id": "1", "url": "x"}'`)
	runner.ProxyURL = ""
	if _, err := runner.Probe(t.Context(), testLink); err == nil {
		t.Error("yt-dlp ran without a proxy")
	}
}

func TestProbe(t *testing.T) {
	// Answers by link, so that the second question of a one-item page can differ.
	runner := fakeRunner(t, `for link; do :; done
case "$link" in
*/video) echo '{"id": "1", "title": "V", "formats": [{"vcodec": "h264"}]}' ;;
*/article) echo '{"_type": "playlist", "extractor_key": "Generic", "entries": [{"_type": "url", "ie_key": "Example", "url": "https://example.test/video"}]}' ;;
*/post) echo '{"_type": "playlist", "extractor_key": "Example", "entries": [{"_type": "video", "id": "1", "title": "V", "extractor_key": "Example", "formats": [{"vcodec": "h264"}]}]}' ;;
*/new-channel) echo '{"_type": "playlist", "extractor_key": "ExampleTab", "title": "C", "entries": [{"_type": "url", "ie_key": "Example", "id": "1", "url": "https://example.test/video"}]}' ;;
*/list) echo '{"_type": "playlist", "extractor_key": "Generic", "title": "L", "entries": [{"id": "1", "_type": "url", "url": "https://example.test/1"}, {"id": "2", "_type": "url", "url": "https://example.test/2"}]}' ;;
*/upcoming) echo '{"id": "1", "title": "V", "live_status": "is_upcoming", "release_timestamp": 1766750400}' ;;
*/private) echo 'WARNING: [example] 1: Private video. Sign in if you have access' >&2; echo '{"id": "1", "title": "V"}' ;;
*/broken) echo 'ERROR: [example] 1: Unable to connect to proxy http://dlish:hunter2@127.0.0.1:1' >&2; echo null; exit 1 ;;
esac`)
	for _, path := range []string{"video", "article", "post", "upcoming"} {
		got, err := runner.Probe(t.Context(), "https://example.test/"+path)
		if err != nil || got.Media == nil || got.Listing != nil || got.Media.Title != "V" {
			t.Errorf("%s: %+v, %v; want a video", path, got, err)
		}
	}
	for path, entries := range map[string]int{"new-channel": 1, "list": 2} {
		got, err := runner.Probe(t.Context(), "https://example.test/"+path)
		if err != nil || got.Listing == nil || got.Media != nil || len(got.Listing.Entries) != entries {
			t.Errorf("%s: %+v, %v; want a listing of %d", path, got, err, entries)
		}
	}
	_, err := runner.Probe(t.Context(), "https://example.test/private")
	_ = wantClass(t, err, model.ErrUnavailable)
	_, err = runner.Probe(t.Context(), "https://example.test/broken")
	if failed := wantClass(t, err, model.ErrNetwork); strings.Contains(failed.Raw, "hunter2") {
		t.Errorf("the proxy credential leaked into %q", failed.Raw)
	}
	if _, err := runner.Probe(t.Context(), "--exec=id"); !errors.Is(err, ErrBadURL) {
		t.Errorf("a bad link gave %v", err)
	}
}

func TestDownload(t *testing.T) {
	runner := fakeRunner(t, `
echo '[download] Destination: media.mp4'
echo 'DLISH-DL {"downloaded_bytes": 9, "total_bytes": 9, "filename": "media.en.vtt"}'
echo 'DLISH-DL {"filename": "/x/media.f137.mp4", "downloaded_bytes": 512, "total_bytes": null, "total_bytes_estimate": 1024.5, "speed": 100.5, "eta": 5}'
echo 'DLISH-DL not json'
echo 'DLISH-PP {"status": "started", "postprocessor": "Merger"}'
echo 'DLISH-PP {"status": "finished", "postprocessor": "Merger"}'
echo '{"id": "1", "url": "https://cdn.test/?SECRET"}' > media.info.json
touch media.mkv media.mp4 media.f137.mp4 media.jpg media.en.srt media.pt-BR.srt media.xx.desktop media.exe other.mkv
ln -s /etc/passwd media.vtt`)
	dir := t.TempDir()
	var progress []model.Progress
	got, err := runner.Download(t.Context(), Request{URL: testLink, Dir: dir}, func(p model.Progress) {
		progress = append(progress, p)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantFiles := map[string]File{
		"media.mkv": {Role: RoleMedia}, "media.jpg": {Role: RoleThumbnail}, "media.info.json": {Role: RoleInfo},
		"media.en.srt": {Role: RoleSubtitle, Lang: "en"}, "media.pt-BR.srt": {Role: RoleSubtitle, Lang: "pt-BR"},
	}
	if len(got.Files) != len(wantFiles) {
		t.Errorf("files: %+v", got.Files)
	}
	for _, file := range got.Files {
		want := wantFiles[filepath.Base(file.Path)]
		if want.Path = file.Path; file != want || filepath.Dir(file.Path) != dir {
			t.Errorf("got %+v, want %+v", file, want)
		}
	}
	wantProgress := []model.Progress{
		{Stage: "download", File: "media.f137.mp4", Downloaded: 512, Total: 1024, Speed: 100.5, ETA: 5 * time.Second}, {Stage: "merge"},
	}
	if !reflect.DeepEqual(progress, wantProgress) {
		t.Errorf("progress: %+v", progress)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, infoName)); len(data) == 0 || strings.Contains(string(data), "SECRET") {
		t.Errorf("info.json was not scrubbed: %s", data)
	}
}

func TestFailedDownloadKeepsPartialFilesOnly(t *testing.T) {
	runner := fakeRunner(t, `echo '{"cookies": "x"}' > media.info.json; echo part > media.mp4.part
echo 'ERROR: unable to download video data: HTTP Error 503: Service Unavailable' >&2; exit 1`)
	dir := t.TempDir()
	_, err := runner.Download(t.Context(), Request{URL: testLink, Dir: dir}, nil)
	_ = wantClass(t, err, model.ErrNetwork)
	if _, err := os.Stat(filepath.Join(dir, "media.mp4.part")); err != nil {
		t.Errorf("the partial file is gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, infoName)); !errors.Is(err, os.ErrNotExist) {
		t.Error("an uncleaned info.json was left behind")
	}
	empty := fakeRunner(t, `echo '{}' > media.info.json`)
	_, err = empty.Download(t.Context(), Request{URL: testLink, Dir: t.TempDir()}, nil)
	_ = wantClass(t, err, model.ErrUnknown)
}

// Cancelling interrupts the whole group first, and kills whatever ignores that.
func TestCancel(t *testing.T) {
	for name, trap := range map[string]string{
		"obedient": `trap 'echo stopped > interrupted; exit 1' INT`,
		"stubborn": `trap 'echo ignored > interrupted' INT`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			runner := fakeRunner(t, trap+`
sh -c 'trap "" INT; echo $$ > child.tmp; mv child.tmp child; while :; do sleep 0.05; done' &
while :; do sleep 0.05; done`)
			ctx, cancel := context.WithCancel(t.Context())
			go func() {
				waitForFile(filepath.Join(dir, "child"))
				cancel()
			}()
			started := time.Now()
			_, err := runner.Download(ctx, Request{URL: testLink, Dir: dir}, nil)
			_ = wantClass(t, err, model.ErrCancelled)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("%v does not unwrap to context.Canceled", err)
			}
			if took := time.Since(started); took > 5*time.Second {
				t.Errorf("took %s", took)
			}
			if !waitForFile(filepath.Join(dir, "interrupted")) {
				t.Error("the process never saw SIGINT")
			}
			pid, _ := os.ReadFile(filepath.Join(dir, "child"))
			child, err := strconv.Atoi(strings.TrimSpace(string(pid)))
			if err != nil {
				t.Fatal(err)
			}
			for range 100 {
				if errors.Is(syscall.Kill(child, 0), syscall.ESRCH) {
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			t.Error("a child process outlived the run")
		})
	}
}

// yt-dlp says nothing on stderr when a filter stops it.
func TestRunningStreamIsAnError(t *testing.T) {
	runner := fakeRunner(t, "exit 101")
	_, err := runner.Download(t.Context(), Request{URL: testLink, Dir: t.TempDir()}, nil)
	_ = wantClass(t, err, model.ErrNotLiveYet)
}

func TestTimeoutIsNotACancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := fakeRunner(t, `exec sleep 30`).Probe(ctx, testLink)
	_ = wantClass(t, err, model.ErrNetwork)
}

func waitForFile(path string) bool {
	for range 250 {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func TestOutputLimits(t *testing.T) {
	tail := &tailBuffer{limit: 4}
	_, _ = tail.Write([]byte("abc"))
	_, _ = tail.Write([]byte("defgh"))
	if tail.String() != "efgh" {
		t.Errorf("tail = %q", tail)
	}
	var lines []string
	writer := &lineWriter{handle: func(line string) { lines = append(lines, line) }}
	for _, part := range []string{"on", "e\r\ntwo\nth", "ree\n", "unfinished"} {
		_, _ = writer.Write([]byte(part))
	}
	if !reflect.DeepEqual(lines, []string{"one", "two", "three"}) {
		t.Errorf("lines = %q", lines)
	}
	big := limitedBuffer{limit: 4}
	if n, err := big.Write([]byte("abcdef")); n != 6 || err != nil || !big.overflowed {
		t.Errorf("over the limit: %d, %v, %v", n, err, big.overflowed)
	}
}
