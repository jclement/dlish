package queue

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

const dashLive = "http_dash_segments_generator"

func (w *world) stream(name, status, protocol string, start time.Time) model.Media {
	w.t.Helper()
	audio := dashLive
	if status == "post_live" {
		audio = protocol
	}
	link := w.fake.Video("example.test", name, map[string]any{
		"live_status": status, "release_timestamp": start.Unix(), "formats": []any{
			map[string]any{"format_id": "134", "url": "https://cdn.test/v", "protocol": protocol, "ext": "mp4", "acodec": "none", "vcodec": "avc1"},
			map[string]any{"format_id": "140", "url": "https://cdn.test/a", "protocol": audio, "ext": "m4a", "vcodec": "none", "acodec": "mp4a"},
		}})
	probe, err := w.queue.Probe(w.t.Context(), link)
	w.must(err)
	return *probe.Media
}

func (w *world) record(m model.Media) store.Item {
	w.t.Helper()
	item, err := w.queue.Record(w.t.Context(), m, store.Route{LibraryID: w.library.ID}, 0, false)
	w.must(err)
	return item
}

func TestRecordAdmission(t *testing.T) {
	w := newWorld(t)
	w.start()
	old := w.stream("old", "is_live", dashLive, time.Now().Add(-13*time.Hour))
	if _, err := w.queue.Record(t.Context(), old, store.Route{LibraryID: w.library.ID}, 0, false); err == nil || !strings.Contains(err.Error(), "12 hours") {
		t.Fatal(err)
	}
	future := time.Now().Add(8 * time.Minute).Truncate(time.Second)
	next := w.record(w.stream("scheduled", "is_upcoming", dashLive, future))
	if j := w.untilJob(next, model.JobWaiting); !j.RunAfter.Equal(future) || j.Attempt != 0 || w.fake.Count("probe scheduled") != 1 {
		t.Fatal(j)
	}
	other := w.record(w.stream("mixed", "is_live", "m3u8_native", time.Now().Add(-20*time.Minute)))
	if j := w.untilJob(other, model.JobNeedsUser); !strings.Contains(j.ErrorText, "can't record") || w.fake.Count("download") != 0 {
		t.Fatal(j, w.fake.Log())
	}
}

func (w *world) fragments() { w.makeTracks(false) }
func (w *world) makeTracks(gap bool) {
	w.t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		w.t.Skip("ffmpeg required")
	}
	for _, track := range []struct{ name, source, codec string }{
		{"134", "testsrc2=size=160x90:rate=25:duration=4", "libx264"},
		{"140", "sine=duration=4", "aac"},
	} {
		path := filepath.Join(w.fake.Dir, track.name+".mp4")
		args := []string{"-v", "error", "-f", "lavfi", "-i", track.source, "-c", track.codec, "-movflags", "empty_moov+frag_keyframe+default_base_moof", "-frag_duration", "500000", path}
		if gap && track.name == "134" {
			args = append(args[:len(args)-1], "-vf", "setpts=PTS+gte(T\\,2)/TB", "-fps_mode", "vfr", path)
		}
		if out, err := exec.Command("ffmpeg", args...).CombinedOutput(); err != nil {
			w.t.Fatal(err, string(out))
		}
		if track.name == "134" {
			data, err := os.ReadFile(path)
			w.must(err)
			last := strings.LastIndex(string(data), "mdat")
			if last < 0 {
				w.t.Fatal("no fragment")
			}
			w.must(os.Truncate(path, int64(last+(len(data)-last)/2)))
		}
	}
}

const writeParts = `
case "$*" in *--abort-on-unavailable-fragments*'--fragment-retries 3'*'--retry-sleep fragment:3'*) ;; *) fail "outages must stop capture";; esac
case "$*" in *--live-from-start*--downloader*native*http_dash_segments_generator*http_dash_segments_generator*) ;; *) fail 'unguarded download';; esac
case "$*" in *"--ffmpeg-location /dev/null/ffmpeg"*"bv[format_id~='^134$']"*"ba[format_id~='^140$']"*) ;; *) fail 'wrong format selector';; esac
for id in 134 140; do
  f=media.f$id.mp4
  head -c 128 "$D/$id.mp4" > "$f.part"
  tail -c +129 "$D/$id.mp4" >> "$f.part"
  echo '{"downloader":{"current_fragment":{"index":3},"fragment_count":12}}' > "$f.ytdl"
done
touch "$D/growing"
`
const blockLive = `
trap '' INT
while [ ! -f "$D/end" ]; do sleep 0.05; done
exit 0
`

func TestRecordStopAndRestart(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.must(w.store.SetSetting(t.Context(), SettingMaxDownloads, "1"))
	w.fake.OnDownload("a", writeParts+`
echo old > media.f140.mp4.part-Frag144.part
echo old > media.f134.mp4.part-Frag2
echo keep > media.f999.mp4.part-Frag2
mkdir media.f140.mp4.part-Frag3
ln -s media.f134.mp4.part media.f140.mp4.part-Frag4
echo '{"downloader":{"current_fragment":{"index":4},"fragment_count":8}}' > media.f140.mp4.ytdl
`+blockLive)
	item := w.record(w.stream("a", "is_live", dashLive, time.Now().Add(-time.Minute)))
	w.start()
	w.until("both tracks", func() bool { _, err := os.Stat(filepath.Join(w.fake.Dir, "growing")); return err == nil })
	another := w.record(w.stream("b", "is_live", "m3u8", time.Now().Add(-20*time.Minute)))
	normal := w.add(w.fake.Video("example.test", "ordinary", nil))
	w.untilJob(normal, model.JobDone)
	if w.job(another).State != model.JobQueued {
		t.Fatal("two recordings")
	}
	w.must(w.stop())
	w.must(w.store.Close())
	w.open(w.dir)
	w.fake.OnDownload("a", `
for id in 134 140; do
 test -s "media.f$id.mp4.part" && test -s "media.f$id.mp4.ytdl" || fail "missing files"
done
test ! -e media.f140.mp4.part-Frag144.part && test ! -e media.f134.mp4.part-Frag2 &&
test -s media.f999.mp4.part-Frag2 && test -d media.f140.mp4.part-Frag3 && test -L media.f140.mp4.part-Frag4 && touch "$D/clean"
touch "$D/resumed"
`+blockLive)
	w.start()
	w.until("resumed", func() bool { _, err := os.Stat(filepath.Join(w.fake.Dir, "resumed")); return err == nil })
	if _, err := os.Stat(filepath.Join(w.fake.Dir, "clean")); err != nil {
		t.Error("fragment cleanup missed a file or touched another entry")
	}
	job := w.job(item)
	w.until("progress", func() bool { p, ok := w.queue.Progress(job.ID); return ok && p.Downloaded > 0 && p.Elapsed > 0 })
	if p, _ := w.queue.Progress(job.ID); p.LiveAge < time.Minute || p.Elapsed != p.LiveAge/4 {
		t.Errorf("expected a quarter of the stream, got %+v", p)
	}
	w.fake.OnSubs("a", `
case "$args" in *--write-info-json*--write-thumbnail*--convert-thumbnails*jpg*) ;; *) fail 'no thumbnail requested';; esac
printf 'picture' >media.jpg
echo '{"id":"a","cookies":"private","http_headers":{"secret":"private"}}' >media.info.json
`)
	w.must(w.queue.StopAndKeep(t.Context(), job.ID))
	w.untilJob(item, model.JobDone)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if got.Media.Partial || got.Media.Duration < 3*time.Second || got.Media.LiveStatus != model.LiveWas {
		t.Fatal(got)
	}
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	decoded, picture, info := false, false, false
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".jpg") {
			picture = true
		}
		if strings.HasSuffix(f.Path, ".info.json") {
			data, err := os.ReadFile(filepath.Join(w.library.Path, f.Path))
			w.must(err)
			info = strings.Contains(string(data), `"id":"a"`) && !strings.Contains(string(data), "private")
		}
		if strings.HasSuffix(f.Path, ".mkv") {
			if out, err := exec.Command("ffmpeg", "-v", "error", "-xerror", "-i", filepath.Join(w.library.Path, f.Path), "-map", "0:v:0", "-map", "0:a:0", "-f", "null", "-").CombinedOutput(); err != nil {
				t.Fatal(err, string(out))
			}
			decoded = true
		}
	}
	if !picture || !info {
		t.Errorf("missing picture or scrubbed metadata: %+v", files)
	}
	if !decoded {
		t.Fatal("no joined recording")
	}
	w.untilJob(another, model.JobNeedsUser)
	replay := w.stream("a", "was_live", "https", time.Now())
	var refused *Refusal
	if _, err = w.queue.Add(t.Context(), replay, store.Route{LibraryID: w.library.ID}, 0, true); !errors.As(err, &refused) || !refused.Known {
		t.Fatal(err)
	}
}

func TestRecordLowDisk(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	var checks atomic.Int32
	w.queue.space = func(string) (int64, int64, error) {
		if checks.Add(1) > 1 {
			return 4_999_999_999, 0, nil
		}
		return 10_000_000_000, 0, nil
	}
	w.fake.OnSubs("disk", `echo '{"cookies":"private"}' >media.info.json; fail "server returned 503"`)
	w.fake.OnDownload("disk", writeParts+blockLive)
	item := w.record(w.stream("disk", "is_live", dashLive, time.Now()))
	w.start()
	w.untilJob(item, model.JobDone)
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !got.Media.Partial {
		t.Fatal("no disk warning")
	}
	if w.fake.Count("subs disk") != 1 {
		t.Error("no attempt to get sidecars")
	}
	for _, f := range files {
		if strings.HasSuffix(f.Path, ".info.json") {
			t.Fatal("filed a failed attempt")
		}
	}
	if checks.Load() < 2 {
		t.Fatal("never checked while recording")
	}
}

func TestRecordEndAndRetryJoin(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	w.fake.OnDownload("end", writeParts+`
mv media.f134.mp4.part media.f134.mp4
mv media.f140.mp4.part media.f140.mp4
sed 's/is_live/was_live/' "$D/end.json" > "$D/new" && mv "$D/new" "$D/end.json"
exit 0
`)
	w.queue.Runner.FFmpeg = filepath.Join(w.dir, "missing")
	w.queue.schedule.unknown = time.Millisecond * 5
	item := w.record(w.stream("end", "is_live", dashLive, time.Now()))
	w.start()
	job := w.untilJob(item, model.JobNeedsUser)
	w.must(w.stop())
	w.must(w.store.Close())
	w.open(w.dir)
	w.start()
	w.must(w.queue.Retry(t.Context(), job.ID))
	w.untilJob(item, model.JobDone)
	if w.fake.Count("download end") != 1 {
		t.Fatal(w.fake.Log())
	}
}

func TestRecordCrashThenPostLive(t *testing.T) {
	w := newWorld(t)
	w.makeTracks(true)
	start := time.Now().Add(-time.Minute)
	w.fake.OnDownload("lost", writeParts+"exit 0")
	item := w.record(w.stream("lost", "is_live", dashLive, start))
	if !w.crash("captured 1") {
		t.Fatal("survived the crash")
	}
	w.stream("lost", "post_live", "http_dash_segments", start)
	w.fake.OnDownload("lost", `
case "$*" in *"http_dash_segments]"*","*"http_dash_segments]"*) ;; *) fail "expected native static DASH";; esac
test -s media.f134.mp4.ytdl && test -s media.f140.mp4.ytdl && touch "$D/continued"
fail "server returned 503"
`)
	w.start()
	j := w.untilJob(item, model.JobWaiting)
	w.fake.OnDownload("lost", `for id in 134 140; do
 echo '{"downloader":{"current_fragment":{"index":12},"fragment_count":12}}' >media.f$id.mp4.ytdl
 done
 exit 0`)
	w.must(w.queue.Retry(t.Context(), j.ID))
	w.untilJob(item, model.JobDone)
	if _, err := os.Stat(filepath.Join(w.fake.Dir, "continued")); err != nil {
		t.Fatal("did not try the remaining fragments")
	}
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !got.Media.Partial {
		t.Fatal("no warning for a one-second gap")
	}
}

func TestRecordAtStartAndFinishAtLimit(t *testing.T) {
	w := newWorld(t)
	w.fragments()
	m := w.stream("later", "is_upcoming", dashLive, time.Now().Add(time.Hour))
	item := w.record(m)
	job := w.job(item)
	if job.State != model.JobWaiting || !job.RunAfter.Equal(m.StartsAt) {
		t.Fatal(job)
	}
	w.fake.OnDownload("later", writeParts+blockLive)
	start := time.Now().Add(-liveLimit + 4*time.Second).Truncate(time.Second)
	w.stream("later", "is_live", dashLive, start)
	w.start()
	w.must(w.queue.Retry(t.Context(), job.ID))
	w.untilJob(item, model.JobDone)
	got, err := w.store.GetItem(t.Context(), item.ID)
	w.must(err)
	if !got.Media.Partial || !got.Media.PublishedAt.Equal(start) || time.Now().Before(start.Add(liveLimit)) {
		t.Fatal(got.Media)
	}
}
