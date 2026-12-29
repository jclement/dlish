package ytdlp

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLiveJoin(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg required")
	}
	dir := t.TempDir()
	tracks := Tracks{Video: "134", Audio: "140"}
	run := func(bin string, args ...string) []byte {
		t.Helper()
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return out
	}
	makeTrack := func(name, source, codec string) {
		run("ffmpeg", "-v", "error", "-y", "-f", "lavfi", "-i", source, "-c", codec, "-g", "25", "-movflags", "empty_moov+frag_keyframe+default_base_moof", "-frag_duration", "1000000", "-f", "mp4", name+".part")
	}
	join := func() []byte {
		t.Helper()
		duration, gap, err := (Runner{}).Join(t.Context(), dir, tracks)
		if err != nil {
			t.Fatal(err)
		}
		if gap || duration < 2800*time.Millisecond || duration > 3200*time.Millisecond {
			t.Errorf("duration %v, gap %t", duration, gap)
		}
		if out := run("ffmpeg", "-v", "error", "-xerror", "-i", "media.mkv", "-f", "null", "-"); len(out) > 0 {
			t.Errorf("decoding: %.200s", out)
		}
		return run("ffprobe", "-v", "error", "-show_entries", "packet=stream_index,dts_time,data_hash", "-show_data_hash", "sha256", "-of", "csv", "media.mkv")
	}
	names := tracks.names()
	makeTrack(names[0], "testsrc2=size=160x90:rate=25:duration=3", "libx264")
	makeTrack(names[1], "sine=duration=6", "aac")
	before := join()
	for _, name := range names {
		path := filepath.Join(dir, name+".part")
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		// Repeat the second complete fragment, including its original decode time.
		var starts [3]int
		pos := 0
		for i := range starts {
			offset := bytes.Index(data[pos:], []byte("moof"))
			if offset < 4 {
				t.Fatal("expected three fragments")
			}
			starts[i] = pos + offset - 4
			pos += offset + 4
		}
		data = bytes.Join([][]byte{data[:starts[2]], data[starts[1]:starts[2]], data[starts[2]:]}, nil)
		if err = os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(before, join()) {
		t.Error("repeating a fragment changed the joined packets")
	}
	makeTrack(names[0], "testsrc2=size=160x90:rate=25:duration=6", "libx264")
	makeTrack(names[1], "sine=duration=3", "aac")
	join()
}

func TestTracksRecorded(t *testing.T) {
	dir := t.TempDir()
	tracks := Tracks{Video: "134", Audio: "140"}
	write := func(i int, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, tracks.names()[i]+".ytdl"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(0, `{"downloader":{"current_fragment":{"index":20},"fragment_count":40}}`)
	for _, data := range []string{"", "{", `{"downloader":{"current_fragment":{"index":5}}}`, `{"downloader":{"current_fragment":{"index":5},"fragment_count":3}}`} {
		write(1, data)
		if got := tracks.Recorded(dir, time.Hour); got != 0 {
			t.Errorf("unknown checkpoint %s gave %v", data, got)
		}
	}
	write(1, `{"downloader":{"current_fragment":{"index":5},"fragment_count":20}}`)
	if got := tracks.Recorded(dir, time.Hour); got != 15*time.Minute {
		t.Errorf("audio behind, got %v", got)
	}
}

func TestTracksRestore(t *testing.T) {
	dir := t.TempDir()
	tracks := Tracks{Video: "134", Audio: "140"}
	for _, name := range tracks.names() {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path+".part", []byte("track"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := savePosition(path+".ytdl", 7, 20); err != nil {
			t.Fatal(err)
		}
	}
	if err := tracks.Backup(dir); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(dir, tracks.names()[0])
	audio := filepath.Join(dir, tracks.names()[1])
	if err := os.WriteFile(video+".ytdl", []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := savePosition(audio+".ytdl", 9, 24); err != nil {
		t.Fatal(err)
	}
	if err := tracks.Resume(dir); err != nil {
		t.Fatal(err)
	}
	if n, _ := checkpoint(video + ".ytdl"); n != 7 {
		t.Fatal(n)
	}
	if n, _ := checkpoint(audio + ".ytdl"); n != 9 {
		t.Fatal(n)
	}
}

func TestTracksBehind(t *testing.T) {
	dir := t.TempDir()
	tracks := Tracks{Video: "134", Audio: "140"}
	for i, name := range tracks.names() {
		path := filepath.Join(dir, name)
		if err := savePosition(path+".ytdl", int64(12-i), 12); err != nil {
			t.Fatal(err)
		}
	}
	check := func(static, want bool) {
		t.Helper()
		got, err := tracks.Behind(dir, static)
		if err != nil || got != want {
			t.Fatalf("static %v, behind %v, want %v, error %v", static, got, want, err)
		}
	}
	check(false, true)
	if err := tracks.Backup(dir); err != nil {
		t.Fatal(err)
	}
	for _, name := range tracks.names() {
		path := filepath.Join(dir, name)
		if err := os.Remove(path + ".ytdl"); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("track"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check(false, true)
	check(true, false)
	path := filepath.Join(dir, tracks.names()[1]+".ytdl")
	if err := savePosition(path, 11, 0); err != nil {
		t.Fatal(err)
	}
	check(false, true)
	if err := savePosition(path, 12, 12); err != nil {
		t.Fatal(err)
	}
	check(false, false)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := tracks.Behind(dir, false); err == nil {
		t.Fatal("a disk error was treated as a finished track")
	}
}
