package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// These tests run the real ffmpeg on small videos it makes itself. They are skipped only where there is
// no ffmpeg, which dlish needs anyway.

func realTools(t *testing.T) Tools {
	t.Helper()
	var tools Tools
	for name, path := range map[string]*string{"ffmpeg": &tools.FFmpeg, "ffprobe": &tools.FFprobe} {
		found, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not installed", name)
		}
		*path = found
	}
	return tools
}

// makeVideo makes a file of this many seconds with a key frame every five.
func makeVideo(t *testing.T, tools Tools, name string, seconds string, codecs ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	args := append([]string{"-v", "error", "-f", "lavfi", "-i", "testsrc=size=160x90:rate=10:duration=" + seconds,
		"-f", "lavfi", "-i", "sine=duration=" + seconds, "-g", "50", "-keyint_min", "50"}, codecs...)
	if said, err := exec.Command(tools.FFmpeg, append(args, path)...).CombinedOutput(); err != nil {
		t.Fatalf("making a video: %v: %s", err, said)
	}
	return path
}

var h264 = []string{"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-c:a", "aac"}

func openSource(t *testing.T, tools Tools, path string) Source {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	prober := Prober{Tools: tools}
	source, err := prober.Open(t.Context(), path, file)
	if err != nil {
		t.Fatal(err)
	}
	return source
}

// startOfPiece reads the time a piece says it starts at, given the header that explains it.
func startOfPiece(t *testing.T, header, piece []byte) time.Duration {
	t.Helper()
	boxes := newBoxReader(bytes.NewReader(append(bytes.Clone(header), piece...)))
	if _, err := boxes.header(); err != nil {
		t.Fatal(err)
	}
	_, start, err := boxes.fragment()
	if err != nil {
		t.Fatal(err)
	}
	return start
}

func near(a, b time.Duration) bool { return (a - b).Abs() <= timeSlack }

// A piece must start at its own key frame: one too early shows the viewer seconds twice.
func TestRemux(t *testing.T) {
	for name, test := range map[string]struct {
		codecs []string
		early  time.Duration // how far decoding may start before showing
	}{
		"plain":    {h264, timeSlack},
		"B-frames": {[]string{"-c:v", "libx264", "-bf", "3", "-pix_fmt", "yuv420p", "-c:a", "aac"}, 400 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tools := realTools(t)
			source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "21", test.codecs...))
			if got := source.Info.pieces; len(got) != 5 || !near(got[2], 10*time.Second) {
				t.Fatalf("pieces start at %v", got)
			}
			if kind := source.Info.RemuxType(); !strings.HasPrefix(kind, `video/mp4; codecs="avc1.`) {
				t.Errorf("the type is %s", kind)
			}
			remuxer := NewRemuxer(tools, t.TempDir())
			var header bytes.Buffer
			if err := remuxer.Header(t.Context(), source, &header); err != nil {
				t.Fatal(err)
			}
			for _, n := range []int{3, 0, 4, 1} { // in any order
				var piece bytes.Buffer
				if err := remuxer.Piece(t.Context(), source, n, &piece); err != nil {
					t.Fatal(err)
				}
				start, want := startOfPiece(t, header.Bytes(), piece.Bytes()), source.Info.pieces[n]
				if start < want-test.early || start > want+timeSlack {
					t.Errorf("piece %d starts at %v, not %v", n, start, want)
				}
			}
			if err := remuxer.Piece(t.Context(), source, 5, io.Discard); !errors.Is(err, ErrNoPiece) {
				t.Errorf("a piece past the end: %v", err)
			}
		})
	}
}

var first, second = Viewer{ID: "first", Item: 1, Title: "A film"}, Viewer{ID: "second", Item: 1, Title: "A film"}

// A header is read from the start of a run whose pieces nobody wants. More than a pipe holds must not
// leave ffmpeg waiting to write it.
func TestHeaderOfLargePieces(t *testing.T) {
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "noise.mkv", "10",
		"-vf", "noise=alls=90:allf=t", "-c:v", "libx264", "-qp", "0", "-c:a", "aac"))
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	remuxer := NewRemuxer(tools, t.TempDir())
	var piece bytes.Buffer
	if err := remuxer.Piece(ctx, source, 0, &piece); err != nil || piece.Len() < 200_000 {
		t.Fatalf("a piece of %d bytes, %v: too small to prove anything", piece.Len(), err)
	}
	for range remuxAtOnce + 1 { // each that hung would keep a place
		if err := remuxer.Header(ctx, source, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
}

// stalled is a viewer who stops reading until the test ends.
type stalled struct {
	begun chan<- struct{}
	until <-chan struct{}
}

func (s stalled) Write(content []byte) (int, error) {
	select {
	case s.begun <- struct{}{}:
	default:
	}
	<-s.until
	return len(content), nil
}

func TestSlowViewersHoldNobodyUp(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "noise.mkv", "10",
		"-vf", "noise=alls=90:allf=t", "-c:v", "libx264", "-qp", "0", "-c:a", "aac"))
	remuxer := NewRemuxer(tools, t.TempDir())
	begun, until := make(chan struct{}, remuxAtOnce), make(chan struct{})
	var slow sync.WaitGroup
	defer slow.Wait()
	defer close(until)
	for range remuxAtOnce {
		file, err := os.Open(source.File.Name())
		if err != nil {
			t.Fatal(err)
		}
		own := source
		own.File = file
		slow.Go(func() {
			defer func() { _ = file.Close() }()
			if err := remuxer.Piece(context.Background(), own, 0, stalled{begun, until}); err != nil {
				t.Errorf("the slow viewer's piece: %v", err)
			}
		})
		<-begun
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if err := remuxer.Header(ctx, source, io.Discard); err != nil {
		t.Errorf("another viewer, while %d read nothing: %v", remuxAtOnce, err)
	}
}

// Past that many slow viewers, a piece is sent without a file to wait in.
func TestSpoolsAreLimited(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "10", h264...))
	remuxer := NewRemuxer(tools, t.TempDir())
	for range cap(remuxer.spools) {
		remuxer.spools <- struct{}{}
	}
	var place int
	if err := remuxer.Piece(t.Context(), source, 0, writerFunc(func(content []byte) (int, error) {
		place = len(remuxer.places) // held while sending, as nothing keeps the rest
		return len(content), nil
	})); err != nil || place != 1 {
		t.Errorf("a piece without a spool: %v, holding %d places", err, place)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(content []byte) (int, error) { return f(content) }

// A piece that ffmpeg did not make must not pass for an empty one, or the page never tries another way.
func TestNothingMadeIsAnError(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "10", h264...))
	for name, script := range map[string]string{"failed": "echo broken >&2; exit 1", "killed": "kill -9 $$", "silent": "exit 0"} {
		t.Run(name, func(t *testing.T) {
			broken := tools
			broken.FFmpeg = filepath.Join(t.TempDir(), "ffmpeg")
			if err := os.WriteFile(broken.FFmpeg, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			var sent bytes.Buffer
			if err := NewRemuxer(broken, t.TempDir()).Piece(t.Context(), source, 0, &sent); err == nil || sent.Len() > 0 {
				t.Errorf("sent %d bytes and said %v", sent.Len(), err)
			}
		})
	}
}

func newTestConverter(t *testing.T, tools Tools) *Converter {
	t.Helper()
	converter, err := NewConverter(tools, filepath.Join(t.TempDir(), "play"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(converter.Close)
	return converter
}

func readAll(t *testing.T, file *os.File, err error) []byte {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	content, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func TestConvert(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "30", h264...))
	converter := newTestConverter(t, tools)
	ctx := t.Context()

	file, err := converter.Header(ctx, source, first, 5)
	header := readAll(t, file, err)
	for _, n := range []int{5, 6, 7, 1, 2, 0} { // to the end, then back
		file, err := converter.Piece(ctx, source, first, n)
		if start := startOfPiece(t, header, readAll(t, file, err)); !near(start, time.Duration(n)*pieceLength) {
			t.Errorf("piece %d starts at %v", n, start)
		}
	}
	if _, err := converter.Piece(ctx, source, first, 8); !errors.Is(err, ErrNoPiece) {
		t.Errorf("a piece past the end: %v", err)
	}
}

// Music is cut only about once a second. Every piece that is listed must come, also the last, when one run
// makes them all.
func TestConvertMusicToItsEnd(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	for _, seconds := range []string{"20.3", "24.4", "22.0", "3.0", "0.5"} {
		t.Run(seconds, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "a.ogg")
			if said, err := exec.Command(tools.FFmpeg, "-v", "error", "-f", "lavfi", "-i", "sine=duration="+seconds, "-c:a", "flac", path).CombinedOutput(); err != nil {
				t.Fatalf("making music: %v: %s", err, said)
			}
			source := openSource(t, tools, path)
			converter := newTestConverter(t, tools)
			file, err := converter.Header(t.Context(), source, first, 0)
			readAll(t, file, err)
			converter.mu.Lock()
			run := converter.running
			converter.mu.Unlock()
			if run != nil { // it may be done already
				<-run.ended
			}
			for n := range strings.Count(source.Info.ConvertPlaylist(0), "#EXTINF") {
				if converter.pieces[pieceID{source.Key, n}] == nil {
					t.Errorf("piece %d of %v never came", n, source.Info.Duration)
				}
			}
		})
	}
}

// The last picture stands still for as long as the sound goes on, in every piece to the end.
func TestConvertSoundLongerThanPicture(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	for _, seconds := range []string{"13", "18", "30"} {
		t.Run(seconds, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "a.mkv")
			if said, err := exec.Command(tools.FFmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=25:duration=12",
				"-f", "lavfi", "-i", "sine=duration="+seconds, "-c:v", "libx264", "-c:a", "aac",
				"-max_interleave_delta", "0", path).CombinedOutput(); err != nil { // else sound comes far before its picture, and seeking misses it
				t.Fatalf("making a video: %v: %s", err, said)
			}
			source := openSource(t, tools, path)
			count := strings.Count(source.Info.ConvertPlaylist(0), "#EXTINF")
			for from := range count { // as after a seek
				converter := newTestConverter(t, tools)
				file, err := converter.Header(t.Context(), source, first, from)
				header := readAll(t, file, err)
				for n := from; n < count; n++ {
					file, err := converter.Piece(t.Context(), source, first, n)
					if err != nil {
						t.Errorf("from piece %d, piece %d of %d: %v", from, n, count, err)
						break
					}
					piece := filepath.Join(t.TempDir(), "piece.mp4")
					if err := os.WriteFile(piece, append(slices.Clone(header), readAll(t, file, nil)...), 0o600); err != nil {
						t.Fatal(err)
					}
					length := pieceLength
					if n == count-1 {
						length = source.Info.Duration - time.Duration(n)*pieceLength
					}
					for kind, rate := range map[string]float64{"v": 25, "a": 44100. / 1024} {
						said, err := exec.Command(tools.FFprobe, "-v", "error", "-select_streams", kind, "-show_entries", "packet=pts_time", "-of", "csv=p=0", piece).Output()
						if err != nil {
							t.Fatal(err)
						}
						if got, want := float64(len(strings.Fields(string(said)))), rate*length.Seconds(); math.Abs(got-want) > 12 {
							t.Errorf("from piece %d, piece %d: %v packets of %s, want about %.0f", from, n, got, kind, want)
						}
					}
				}
			}
		})
	}
}

// Where the sound ends first, ffmpeg must give out pieces as it goes, not convert the whole video for one.
func TestConvertSoundEndsEarly(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	path := filepath.Join(t.TempDir(), "a.mkv")
	if said, err := exec.Command(tools.FFmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=160x90:rate=25:duration=800",
		"-f", "lavfi", "-i", "sine=duration=6", "-c:v", "libx264", "-preset", "ultrafast", "-c:a", "aac", path).CombinedOutput(); err != nil {
		t.Fatalf("making a video: %v: %s", err, said)
	}
	source := openSource(t, tools, path)
	progress := filepath.Join(t.TempDir(), "progress")
	script := fmt.Sprintf("#!/bin/sh\nexec '%s' -stats_period 0.1 -progress '%s' \"$@\"\n", tools.FFmpeg, progress)
	tools.FFmpeg = filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(tools.FFmpeg, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := newTestConverter(t, tools).Piece(t.Context(), source, first, 0)
	readAll(t, file, err)
	said, err := os.ReadFile(progress)
	if err != nil {
		t.Fatal(err)
	}
	var pictures int
	for _, line := range strings.Split(string(said), "\n") {
		if count, isCount := strings.CutPrefix(line, "frame="); isCount {
			pictures, _ = strconv.Atoi(strings.TrimSpace(count))
		}
	}
	// It may be 30 pieces ahead, which is 3,000 pictures, and a little more is on its way.
	t.Logf("%d of 20000 pictures were converted before the first piece came", pictures)
	if pictures > 8000 {
		t.Errorf("the first piece waited for %d pictures", pictures)
	}
}

// Black is only for what comes after the last picture, which files tell in different ways.
func TestConvertPictureThatStartsLateOrStandsStill(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	for _, test := range []struct {
		name, file, offset, length string
		piece                      int
		isBlack                    bool
	}{
		{"one picture from the start", "a.mp4", "0", "0.04", 0, false},
		{"late, while it lasts", "a.mp4", "8", "10", 3, false},
		{"late, afterwards", "a.mp4", "8", "10", 5, true},
		{"late in Matroska, while it lasts", "a.mkv", "8", "10", 3, false},
		{"late in Matroska, afterwards", "a.mkv", "8", "10", 5, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), test.file)
			if said, err := exec.Command(tools.FFmpeg, "-v", "error", "-itsoffset", test.offset, "-f", "lavfi", "-i", "testsrc=size=160x90:rate=25:duration="+test.length,
				"-f", "lavfi", "-i", "sine=duration=30", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-max_interleave_delta", "0", path).CombinedOutput(); err != nil {
				t.Fatalf("making a video: %v: %s", err, said)
			}
			source := openSource(t, tools, path)
			converter := newTestConverter(t, tools)
			file, err := converter.Header(t.Context(), source, first, test.piece)
			content := readAll(t, file, err)
			file, err = converter.Piece(t.Context(), source, first, test.piece)
			piece := filepath.Join(t.TempDir(), "piece.mp4")
			if err := os.WriteFile(piece, append(content, readAll(t, file, err)...), 0o600); err != nil {
				t.Fatal(err)
			}
			light, err := exec.Command(tools.FFmpeg, "-v", "error", "-i", piece, "-map", "0:v", "-frames:v", "1", "-vf", "scale=1:1:flags=area,format=gray",
				"-f", "rawvideo", "-").Output()
			if err != nil || len(light) != 1 {
				t.Fatalf("no picture: %v, %v", light, err)
			}
			if isBlack := light[0] < 30; isBlack != test.isBlack {
				t.Errorf("light %d of 255, want black: %v", light[0], test.isBlack)
			}
		})
	}
}

func TestHeaderPastTheEnd(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "10", h264...))
	file, err := newTestConverter(t, tools).Header(t.Context(), source, first, 9_999_999)
	if header := readAll(t, file, err); len(header) == 0 {
		t.Error("the header is empty")
	}
}

func TestOneConversionAtATime(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	// Longer than a conversion runs ahead, so that it cannot finish by itself.
	source := openSource(t, tools, makeVideo(t, tools, "a.mkv", "400", h264...))
	converter := newTestConverter(t, tools)
	ctx := t.Context()

	file, err := converter.Piece(ctx, source, first, 0)
	readAll(t, file, err)
	var busy *BusyError
	if _, err := converter.Piece(ctx, source, second, 50); !errors.As(err, &busy) || busy.Title != "A film" {
		t.Fatalf("a second viewer: %v", err)
	}
	converter.mu.Lock()
	run := converter.running
	converter.mu.Unlock()
	converter.Leave(second.ID, second.Item) // not theirs to stop
	converter.Leave(first.ID, 7)            // about another video
	select {
	case <-run.ended:
		t.Fatal("another viewer stopped the conversion")
	default:
	}
	converter.Leave(first.ID, first.Item)
	select {
	case <-run.ended:
	case <-time.After(10 * time.Second):
		t.Fatal("ffmpeg still runs after its viewer left")
	}
	file, err = converter.Piece(ctx, source, second, 50)
	readAll(t, file, err)

	converter.Close()
	if _, err := converter.Piece(ctx, source, second, 90); !errors.Is(err, ErrEnded) {
		t.Errorf("after stopping: %v", err)
	}
}

func TestConverterEmptiesItsFolder(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "7"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewConverter(Tools{}, dir); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("left over: %v, %v", left, err)
	}
}

// TestHostileFiles checks that a file cannot make ffmpeg open anything else.
func TestHostileFiles(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	secret := makeVideo(t, tools, "secret.mkv", "2", h264...)
	for name, content := range map[string]string{
		"a playlist":    "#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2,\nfile://" + secret + "\n#EXT-X-ENDLIST\n",
		"a concat list": "ffconcat version 1.0\nfile '" + secret + "'\n",
		"text":          "not a video",
		"nothing":       "",
	} {
		path := filepath.Join(t.TempDir(), "video.mkv")
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if info, err := tools.Probe(t.Context(), file); !errors.Is(err, ErrUnplayable) {
			t.Errorf("%s: %+v, %v", name, info, err)
		}
		_ = file.Close()
	}
}

func TestCancelledProbe(t *testing.T) {
	t.Parallel()
	tools := realTools(t)
	file, err := os.Open(makeVideo(t, tools, "a.mkv", "2", h264...))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tools.Probe(ctx, file); err == nil {
		t.Error("a cancelled probe answered")
	}
}

// ---- Types ----

func TestVideoTag(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		codec, profile string
		level, depth   int
		pixels, rate   float64
		want           string
	}{
		{"vp9", "Profile 0", -99, 8, 1920 * 1080, 30, "vp09.00.40.08"},
		{"vp9", "Profile 2", -99, 10, 3840 * 2160, 59.94, "vp09.02.51.10"},
		{"av1", "Main", 13, 8, 3840 * 2160, 60, "av01.0.13M.08"},
		{"h264", "High", 40, 8, 1920 * 1080, 30, "avc1.640028"},
		{"h264", "Constrained Baseline", 30, 8, 640 * 360, 30, "avc1.42E01E"},
		{"theora", "", 0, 8, 1, 30, ""},
	} {
		if got := videoTag(test.codec, test.profile, test.level, test.depth, test.pixels, test.rate); got != test.want {
			t.Errorf("%s %s: got %q, want %q", test.codec, test.profile, got, test.want)
		}
	}
	silent := Info{container: "video/x-matroska", Video: &Video{Tag: "vp8"}}
	if got := silent.FileType(); got != `video/x-matroska; codecs="vp8"` {
		t.Errorf("a silent video is %s", got)
	}
	silent.Audio = &Audio{Codec: "wmav2"}
	if got := silent.FileType(); got != "" {
		t.Errorf("a sound no browser knows gives %s", got)
	}
}

func TestPlaylists(t *testing.T) {
	t.Parallel()
	info := Info{Duration: 10 * time.Second, pieces: joinShort([]time.Duration{0, time.Second, 5 * time.Second, 6 * time.Second})}
	if got := info.RemuxPlaylist(); strings.Count(got, "#EXTINF:5.000,") != 2 || !strings.Contains(got, `URI="header.mp4"`) {
		t.Error(got)
	}
	got := info.ConvertPlaylist(9 * time.Second)
	if strings.Count(got, "#EXTINF:4.000,") != 2 || !strings.Contains(got, "#EXTINF:2.000,\n2.m4s\n") || !strings.Contains(got, `URI="header.mp4?from=2"`) {
		t.Error(got)
	}
	if !strings.Contains(got, "\n#EXT-X-START:TIME-OFFSET=9.000,PRECISE=YES\n") || strings.Contains(info.ConvertPlaylist(0), "#EXT-X-START") {
		t.Errorf("a player without media sources starts elsewhere: %s", got)
	}
	info.Duration = 8300 * time.Millisecond
	if got := info.ConvertPlaylist(0); !strings.Contains(got, "#EXTINF:4.300,\n1.m4s\n#EXT-X-ENDLIST") {
		t.Errorf("a short rest is a piece of its own: %s", got)
	}
	for name, want := range map[string]int{"0.m4s": 0, "12.m4s": 12, "012.m4s": -1, "-1.m4s": -1, "+1.m4s": -1, "x.m4s": -1, "1": -1, "../1.m4s": -1} {
		if n, ok := PieceNumber(name); ok != (want >= 0) || ok && n != want {
			t.Errorf("%s is %d, %v", name, n, ok)
		}
	}
}

// ---- Damaged files ----

func FuzzReadKeyframes(f *testing.F) {
	f.Add([]byte("\x1a\x45\xdf\xa3\x80\x18\x53\x80\x67\xff\x1c\x53\xbb\x6b\x84\xbb\x82\xb3\x80"))
	f.Fuzz(func(t *testing.T, file []byte) {
		times, err := readKeyframes(bytes.NewReader(file), int64(len(file)))
		if (err == nil) != (len(times) > 0) {
			t.Fatalf("%v, %v", times, err)
		}
	})
}

func FuzzBoxes(f *testing.F) {
	f.Add(binary.BigEndian.AppendUint32(nil, 8))
	f.Add([]byte("\x00\x00\x00\x10moov\x00\x00\x00\x08trak\x00\x00\x00\x08moof\x00\x00\x00\x08mdat"))
	f.Fuzz(func(t *testing.T, stream []byte) {
		boxes := newBoxReader(bytes.NewReader(stream))
		if _, err := boxes.header(); err != nil {
			return
		}
		for {
			if _, _, err := boxes.fragment(); err != nil {
				return
			}
		}
	})
}
