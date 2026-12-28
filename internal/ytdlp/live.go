package ytdlp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const (
	generated = "http_dash_segments_generator"
	static    = "http_dash_segments"
)

var formatID = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// Tracks pins the two format IDs across restarts. A different choice would
// start new files and strand the recording we already have.
type Tracks struct {
	Video, Audio string
	urls         [2]string // freshly signed links, never saved
}

func unsupportedLive() error {
	return &Error{Class: model.ErrUnsupported, Message: "dlish can't record this stream. It can get the video after it ends."}
}

// Live asks for the formats available from the beginning. The ordinary
// probe can see a completely different set, including only live HLS.
func (r Runner) Live(ctx context.Context, req Request, want model.Media, saved Tracks) (model.Media, Tracks, error) {
	link, err := ParseURL(req.URL)
	if err != nil {
		return model.Media{}, saved, err
	}
	r.FFmpeg = "/dev/null/ffmpeg"
	out := limitedBuffer{limit: maxInfoBytes}
	args := append(r.commonArgs(), "--live-from-start", "--dump-single-json", "--ignore-no-formats-error", "--playlist-items", "1", "--", link.String())
	if err = r.run(ctx, invocation{args: args, cookies: req.Cookies, stdout: &out}); err != nil {
		return model.Media{}, saved, err
	}
	data, err := parseInfo(out.data.Bytes())
	if err != nil {
		return model.Media{}, saved, err
	}
	media := data.media(link)
	if media.ID != want.ID || media.Extractor != want.Extractor || data.isList() {
		return model.Media{}, saved, unsupportedLive()
	}
	if data.text("live_status") == string(model.LiveWas) || data.text("live_status") == string(model.LiveNone) {
		return media, saved, nil
	}
	if media.LiveStatus == model.LiveNone || media.LiveStatus == model.LiveWas {
		return model.Media{}, saved, unsupportedLive()
	}
	if media.LiveStatus == model.LiveUpcoming {
		return media, saved, nil
	}
	protocol := generated
	if media.LiveStatus != model.LiveNow {
		if saved.Video == "" || media.LiveStatus != model.LivePost {
			return media, saved, unsupportedLive()
		}
		protocol = static
	}
	var pair Tracks
	// yt-dlp sorts worst to best. Only fragmented MP4 tracks are joinable here.
	for _, f := range data.objects("formats") {
		id := f.text("format_id")
		if f.text("protocol") != protocol || !formatID.MatchString(id) {
			continue
		}
		if _, err := ParseURL(f.text("url")); err != nil {
			continue
		}
		if f.text("acodec") == "none" && f.text("ext") == "mp4" && (saved.Video == id || saved.Video == "" && (req.Profile.MaxHeight == 0 || int(f.number("height")) <= req.Profile.MaxHeight)) {
			pair.Video = id
			pair.urls[0] = f.text("url")
		}
		if f.text("vcodec") == "none" && (f.text("ext") == "m4a" || f.text("ext") == "mp4") && (saved.Audio == "" || saved.Audio == id) {
			pair.Audio = id
			pair.urls[1] = f.text("url")
		}
	}
	if pair.Video == "" || pair.Audio == "" || pair.Audio == pair.Video {
		return media, saved, unsupportedLive()
	}
	return media, pair, nil
}

// Capture repeats all filters at download time. downloader/__init__.py
// dispatches two generated tracks together to DashSegmentsFD. After the
// stream ends, static DASH runs natively one track at a time. In either
// case yt-dlp has no ffmpeg available, even for its own post-processing.
func (r Runner) Capture(ctx context.Context, req Request, media model.Media, tracks Tracks) error {
	link, err := ParseURL(req.URL)
	if err != nil {
		return err
	}
	if !tracks.Valid() || !formatID.MatchString(media.ID) {
		return unsupportedLive()
	}
	if err := tracks.clearFragments(req.Dir); err != nil {
		return err
	}
	protocol, join, output := generated, "+", "media.mp4"
	if media.LiveStatus == model.LivePost {
		protocol, join, output = static, ",", "media.f%(format_id)s.mp4"
	}
	filter := "[protocol=" + protocol + "][url~='^https?://']"
	// Equality treats numeric IDs as numbers, although format_id is a string.
	formats := "bv[format_id~='^" + tracks.Video + "$']" + filter + join + "ba[format_id~='^" + tracks.Audio + "$']" + filter
	r.FFmpeg = "/dev/null/ffmpeg"
	args := append(r.commonArgs(), "--live-from-start", "--downloader", "native", "--no-check-formats", "--fixup", "never", "--abort-on-unavailable-fragments",
		"--fragment-retries", "3", "--retry-sleep", "fragment:3", "--retries", "3", "--retry-sleep", "http:3",
		"--playlist-items", "1", "--match-filters", "id ~= '^"+media.ID+"$'", "--format", formats, "--merge-output-format", "mp4", "--output", output, "--", link.String())
	return r.run(ctx, invocation{args: args, cookies: req.Cookies, dir: req.Dir, stdout: io.Discard, recording: true})
}

// Valid checks a saved pair before using either ID as part of a path.
func (t Tracks) Valid() bool {
	return formatID.MatchString(t.Video) && formatID.MatchString(t.Audio) && t.Video != t.Audio
}

func (t Tracks) names() []string {
	return []string{"media.f" + t.Video + ".mp4", "media.f" + t.Audio + ".mp4"}
}

// Size counts each track once, including the moment yt-dlp renames a part.
func (t Tracks) Size(dir string) (int64, error) {
	sizes, err := t.Sizes(dir)
	return sizes[0] + sizes[1], err
}

// Sizes lets the monitor notice one stalled track even when its peer grows.
func (t Tracks) Sizes(dir string) ([2]int64, error) {
	var total [2]int64
	for i, name := range t.names() {
		for _, suffix := range []string{"", ".part"} {
			file, err := os.Lstat(filepath.Join(dir, name+suffix))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return total, err
			}
			if !file.Mode().IsRegular() {
				return total, errors.New("unexpected file in the recording folder")
			}
			total[i] = file.Size()
			break
		}
	}
	return total, nil
}

// A Range request for the tail of an interrupted fragment can fail even
// when the whole fragment is available. Leave the track and its count alone.
func (t Tracks) clearFragments(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		for _, name := range t.names() {
			if !strings.HasPrefix(entry.Name(), name+".part-Frag") {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Mode().IsRegular() {
				if err = os.Remove(filepath.Join(dir, entry.Name())); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkpoint(path string) (int64, int64) {
	index, count, _ := readPosition(path)
	return index, count
}

func readPosition(path string) (int64, int64, error) {
	var state struct {
		Downloader struct {
			Current struct{ Index int64 } `json:"current_fragment"`
			Count   int64                 `json:"fragment_count"`
		}
	}
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, 0, err
	}
	if json.Unmarshal(data, &state) != nil {
		return 0, 0, nil
	}
	return state.Downloader.Current.Index, state.Downloader.Count, nil
}

// Recorded estimates how much can be played with both picture and sound.
// The live generator reports the last known count separately for each track.
func (t Tracks) Recorded(dir string, age time.Duration) time.Duration {
	if age <= 0 {
		return 0
	}
	recorded := age
	for _, name := range t.names() {
		index, count := checkpoint(filepath.Join(dir, name+".ytdl"))
		if index <= 0 || count < index {
			return 0
		}
		recorded = min(recorded, time.Duration(float64(age)*float64(index)/float64(count)))
	}
	return recorded
}

// Join reads only the two local descriptors. A cut through the last
// fragment may still leave hours of complete packets before it.
func (r Runner) Join(ctx context.Context, dir string, t Tracks) (time.Duration, bool, error) {
	args := []string{"-nostdin", "-v", "error"}
	var files []*os.File
	for i, name := range t.names() {
		file, err := os.Open(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			file, err = os.Open(filepath.Join(dir, name+".part"))
		}
		if err != nil {
			return 0, false, err
		}
		defer func() { _ = file.Close() }()
		files = append(files, file)
		args = append(args, "-protocol_whitelist", "fd", "-format_whitelist", "mov", "-fflags", "+discardcorrupt", "-fd", strconv.Itoa(3+i), "-i", "fd:")
	}
	bin := cmp.Or(r.FFmpeg, "ffmpeg")
	out, err := os.CreateTemp(dir, "join-")
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = os.Remove(out.Name()) }()
	// A kill between flushing a fragment and updating its checkpoint can
	// repeat it. Keep the highest decode timestamp in register zero per
	// stream and drop packets already seen. Presentation order can differ.
	const deduplicate = "noise=drop='if(isnan(dts),0,if(n*lte(dts,ld(0)),1,0*st(0,dts)))'"
	cmd := exec.CommandContext(ctx, bin, append(args, "-map", "0:v:0", "-map", "1:a:0", "-c", "copy", "-bsf", deduplicate, "-shortest", "-f", "matroska", "fd:")...)
	cmd.Stdout = out
	cmd.Dir, cmd.ExtraFiles = dir, files
	err = cmd.Run()
	closeErr := out.Close()
	if err != nil {
		return 0, false, fmt.Errorf("joining picture and sound: %w", err)
	}
	if closeErr != nil {
		return 0, false, closeErr
	}
	if err = os.Rename(out.Name(), filepath.Join(dir, "media.mkv")); err != nil {
		return 0, false, err
	}
	return inspectRecording(ctx, dir)
}

// Read decode times in order, independently for picture and sound. B-frames
// can make presentation times go backwards.
func inspectRecording(ctx context.Context, dir string) (time.Duration, bool, error) {
	file, err := os.Open(filepath.Join(dir, "media.mkv"))
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = file.Close() }()
	cmd := exec.CommandContext(ctx, "ffprobe", "-v", "error", "-protocol_whitelist", "fd", "-format_whitelist", "matroska", "-fd", "3", "-i", "fd:", "-show_entries", "packet=stream_index,dts_time:format=duration", "-of", "csv")
	cmd.ExtraFiles = []*os.File{file}
	var last [2]float64
	var seen [2]bool
	var duration time.Duration
	gap := false
	cmd.Stdout = &lineWriter{handle: func(line string) {
		kind, fields, _ := strings.Cut(line, ",")
		if kind == "format" {
			seconds, _ := strconv.ParseFloat(fields, 64)
			duration = time.Duration(seconds * float64(time.Second))
			return
		}
		index, stamp, _ := strings.Cut(fields, ",")
		i, err := strconv.Atoi(index)
		if err != nil || i < 0 || i > 1 {
			return
		}
		seconds, err := strconv.ParseFloat(stamp, 64)
		if err != nil {
			return
		}
		if seen[i] && seconds-last[i] > .5 {
			gap = true
		}
		last[i], seen[i] = seconds, true
	}}
	if err := cmd.Run(); err != nil {
		return 0, false, err
	}
	if !seen[0] || !seen[1] {
		return 0, false, errors.New("the recording is missing picture or sound")
	}
	if duration <= 0 {
		return 0, false, errors.New("cannot read the duration of the joined recording")
	}
	return duration, gap, nil
}

// LiveSidecars keeps the unsanitized JSON out of filing, even across a
// crash. Only a local image may be passed to the thumbnail converter.
func (r Runner) LiveSidecars(ctx context.Context, dir string, m model.Media, cookies string) error {
	link, err := ParseURL(m.URL)
	if err != nil {
		return err
	}
	if !formatID.MatchString(m.ID) {
		return unsupportedLive()
	}
	tmp, err := os.MkdirTemp(dir, "sidecars-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	args := append(r.commonArgs(), "--skip-download", "--no-check-formats", "--ignore-no-formats-error", "--playlist-items", "1",
		"--match-filters", "id ~= '^"+m.ID+"$'", "--output", outputTemplate, "--write-info-json", "--no-write-playlist-metafiles",
		"--write-thumbnail", "--convert-thumbnails", "jpg", "--postprocessor-args", "ffmpeg_i:-protocol_whitelist file -format_whitelist image2,gif", "--", link.String())
	if err = r.run(ctx, invocation{args: args, cookies: cookies, dir: tmp, stdout: io.Discard}); err != nil {
		return err
	}
	for _, name := range []string{infoName, "media.jpg"} {
		src := filepath.Join(tmp, name)
		if f, err := os.Lstat(src); err != nil || !f.Mode().IsRegular() || f.Size() == 0 {
			continue
		}
		if name == infoName && scrubInfoFile(src) != nil {
			continue
		}
		_ = os.Rename(src, filepath.Join(dir, name))
	}
	return nil
}
