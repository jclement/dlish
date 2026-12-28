// Package ytdlptest stands a shell script in for yt-dlp, so that tests can run everything from a
// pasted link to files in a library without the internet. Only tests import it.
package ytdlptest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Fake is a folder of pretend videos and the script that serves them. A link's last part is the
// video's name.
type Fake struct {
	t   testing.TB
	Dir string
}

// New makes an empty fake.
func New(t testing.TB) *Fake { return &Fake{t, t.TempDir()} }

// script notes each run in the log, then answers from the files of the video. A download leaves what
// yt-dlp leaves: the info file as it writes it, secrets included, a thumbnail and the video.
const script = `#!/bin/sh
D='{dir}'; V='{version}'; mode=download; cookies=none; type=mkv; before=
for arg; do
  case "$arg" in --dump-single-json) mode=probe ;; --skip-download) mode=subs ;; --extract-audio) type=m4a ;; --version) echo "$V"; exit 0 ;; esac
  [ "$before" = --cookies ] && cookies=cookies
  before=$arg
done
name=${arg##*/}
none() { echo '[info] There are no subtitles for the requested languages'; }
fail() { echo "ERROR: [fake] $name: $1" >&2; exit 1; }
progress() { echo "DLISH-DL {\"filename\": \"$1\", \"downloaded_bytes\": $2, \"total_bytes\": $3, \"speed\": 1000, \"eta\": 1}"; }
echo "$mode $name $V $cookies" >> "$D/log"
[ -f "$D/$name.json" ] || fail "Unsupported URL: $arg"
if [ $mode = probe ]; then
  [ -f "$D/$name.probe" ] && . "$D/$name.probe"
  cat "$D/$name.json"
  exit 0
fi
if [ $mode = subs ]; then
  args="$*"
  if [ -f "$D/$name.subs" ]; then . "$D/$name.subs"; else none; fi
  exit 0
fi
[ -f "$D/$name.download" ] && . "$D/$name.download"
progress media.f1.mp4 0 1000
progress media.f1.mp4 1000 1000
progress media.f2.m4a 0 100
progress media.f2.m4a 100 100
echo 'DLISH-PP {"status": "started", "postprocessor": "Merger"}'
sed 's/^{/{"cookies": "secret=1", "http_headers": {"Cookie": "secret=1"}, /' "$D/$name.json" > media.info.json
printf '\377\330\377\340 picture of %s' "$name" > media.jpg
printf 'video %s' "$name" > media.$type
`

// Bin writes the script as one version of yt-dlp and returns its path.
func (f *Fake) Bin(version string) string {
	f.t.Helper()
	path := filepath.Join(f.t.TempDir(), "yt-dlp")
	content := strings.NewReplacer("{dir}", f.Dir, "{version}", version).Replace(script)
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		f.t.Fatal(err)
	}
	return path
}

// Video adds a video and returns its link. extra replaces or adds fields of yt-dlp's info.
func (f *Fake) Video(host, name string, extra map[string]any) string {
	f.t.Helper()
	link := "https://" + host + "/" + name
	info := map[string]any{
		"_type": "video", "id": name, "title": "Video " + name, "extractor_key": "Fake", "webpage_url": link,
		"channel": "Test Channel", "channel_id": "C1", "duration": 60, "timestamp": 1766750400, "live_status": "not_live",
		"formats": []any{map[string]any{"vcodec": "h264", "acodec": "aac", "url": "https://cdn.test/1"}},
	}
	for field, value := range extra {
		info[field] = value
	}
	encoded, err := json.Marshal(info)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(name+".json", string(encoded))
	return link
}

// List adds a playlist and returns its link. Its entries are links from Video, or whole entries of
// yt-dlp's flat listing. extra replaces or adds fields; a channel has "channel_id" equal to "id".
func (f *Fake) List(host, name string, entries []any, extra map[string]any) string {
	f.t.Helper()
	listed := make([]any, len(entries))
	for i, entry := range entries {
		if link, isLink := entry.(string); isLink {
			id := link[strings.LastIndex(link, "/")+1:]
			entry = map[string]any{"_type": "url", "ie_key": "Fake", "id": id, "url": link, "title": "Video " + id}
		}
		listed[i] = entry
	}
	info := map[string]any{"_type": "playlist", "extractor_key": "FakeList", "title": "List " + name, "entries": listed}
	for field, value := range extra {
		info[field] = value
	}
	return f.Video(host, name, info)
}

// OnDownload runs shell commands at the start of a video's downloads. They may call fail with
// yt-dlp's words, call progress with a file, bytes and total, and read $V, $D and $cookies.
func (f *Fake) OnDownload(name, commands string) { f.write(name+".download", commands+"\n") }

// OnProbe does the same for lookups.
func (f *Fake) OnProbe(name, commands string) { f.write(name+".probe", commands+"\n") }

// OnSubs does the same for runs that fetch only subtitles, and can read their arguments in $args. A video without
// it has none, which commands say by calling none. Files go to the working folder, such as media.en.srt.
func (f *Fake) OnSubs(name, commands string) { f.write(name+".subs", commands+"\n") }

// Log returns one line for each run: "probe", "download" or "subs", the video, the version, and "cookies" or
// "none".
func (f *Fake) Log() []string {
	content, err := os.ReadFile(filepath.Join(f.Dir, "log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(content)), "\n")
}

// Count says how many runs' lines start with prefix.
func (f *Fake) Count(prefix string) int {
	count := 0
	for _, line := range f.Log() {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

// Touch creates a file that commands may wait for in $D.
func (f *Fake) Touch(name string) { f.write(name, "") }

func (f *Fake) write(name, content string) {
	f.t.Helper()
	// Replaced in one step, as a script may be reading it.
	path := filepath.Join(f.Dir, name)
	if err := os.WriteFile(path+".new", []byte(content), 0o644); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		f.t.Fatal(err)
	}
}
