// What a file holds, in the terms browsers use to say whether they can play it.
package playback

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Info describes a media file.
type Info struct {
	Duration time.Duration
	Video    *Video // nil for music
	Audio    *Audio // nil for a silent video
	Chapters []Chapter
	// container is the file's own type, such as "video/x-matroska".
	container string
	// pieces are the times where repackaged pieces start. Empty if the file cannot be repackaged.
	pieces []time.Duration
}

// Video is a file's picture.
type Video struct {
	Codec         string // ffmpeg's name
	Tag           string // the name in a type, such as "vp09.00.41.08"; empty if browsers have none
	Width, Height int
	Rate          float64 // pictures a second
	IsReordered   bool    // it has B-frames, so pictures are stored in another order than shown
	// End is when the pictures end, which may be before the file does. Zero if it does not say.
	End time.Duration
}

// Audio is a file's sound.
type Audio struct{ Codec, Tag string }

// Chapter is a named part of a video.
type Chapter struct {
	Start time.Duration
	Title string
}

// FileType is the media type of the file as it is, for a browser to judge. It is empty if the file has a
// codec that no browser plays.
func (i Info) FileType() string { return i.typeAs(i.container) }

// RemuxType is the media type of the repackaged file, or empty if it cannot be repackaged.
func (i Info) RemuxType() string {
	if len(i.pieces) == 0 {
		return ""
	}
	return i.typeAs("video/mp4")
}

func (i Info) typeAs(container string) string {
	var codecs []string
	if i.Video != nil {
		codecs = append(codecs, i.Video.Tag)
	}
	if i.Audio != nil {
		codecs = append(codecs, i.Audio.Tag)
	}
	for _, codec := range codecs {
		if codec == "" {
			return ""
		}
	}
	if container == "" || len(codecs) == 0 {
		return ""
	}
	return fmt.Sprintf("%s; codecs=%q", container, strings.Join(codecs, ", "))
}

// ---- ffprobe ----

type probed struct {
	Streams []struct {
		Type        string `json:"codec_type"`
		Codec       string `json:"codec_name"`
		Profile     string
		Level       int
		PixelFormat string `json:"pix_fmt"`
		Reordered   int    `json:"has_b_frames"`
		Width       int
		Height      int
		FrameRate   string `json:"avg_frame_rate"`
		Start       string `json:"start_time"`
		Duration    string
		Tags        struct{ Duration string } // where Matroska has it, as 01:02:03.456
		Disposition struct {
			AttachedPicture int `json:"attached_pic"`
		}
	}
	Chapters []struct {
		Start string `json:"start_time"`
		Tags  struct{ Title string }
	}
	Format struct {
		Name     string `json:"format_name"`
		Start    string `json:"start_time"`
		Duration string
	}
}

// Probe reads what a file holds. It reads little of the file, so it is quick on a network share.
func (t Tools) Probe(ctx context.Context, file *os.File) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, probeLimit)
	defer cancel()
	content, err := output(command(ctx, t.FFprobe, file, nil,
		[]string{"-show_streams", "-show_chapters", "-show_format", "-of", "json"}))
	if err != nil {
		return Info{}, err
	}
	var found probed
	if err := json.Unmarshal(content, &found); err != nil {
		return Info{}, fmt.Errorf("reading ffprobe's answer: %w", err)
	}
	info := found.info()
	if info.Video == nil && info.Audio == nil {
		return Info{}, fmt.Errorf("%w: %w: it holds neither picture nor sound", ErrUnplayable, ErrDamaged)
	}
	if info.Video != nil && info.container == "video/x-matroska" && fitsMP4[info.Video.Codec] &&
		(info.Audio == nil || fitsMP4[info.Audio.Codec]) {
		status, err := file.Stat()
		if err != nil {
			return Info{}, err
		}
		keyframes, err := readKeyframes(file, status.Size())
		if err != nil && !errors.Is(err, errNoIndex) {
			return Info{}, err
		}
		info.pieces = joinShort(keyframes)
	}
	return info, nil
}

// clockTime reads hours, minutes and seconds. It is zero for anything else.
func clockTime(text string) time.Duration {
	hours, rest, _ := strings.Cut(text, ":")
	minutes, rest, _ := strings.Cut(rest, ":")
	h, err1 := strconv.Atoi(hours)
	m, err2 := strconv.Atoi(minutes)
	if err1 != nil || err2 != nil || h < 0 || h > 1000 || m < 0 || m > 59 {
		return 0
	}
	return time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + seconds(rest)
}

func (p probed) info() Info {
	info := Info{Duration: seconds(p.Format.Duration)}
	for _, stream := range p.Streams {
		switch {
		case stream.Type == "video" && info.Video == nil && stream.Disposition.AttachedPicture == 0:
			info.Video = &Video{Codec: stream.Codec, Width: stream.Width, Height: stream.Height, Rate: rate(stream.FrameRate),
				IsReordered: stream.Reordered > 0, End: clockTime(stream.Tags.Duration),
				Tag: videoTag(stream.Codec, stream.Profile, stream.Level, depth(stream.PixelFormat),
					float64(stream.Width*stream.Height), rate(stream.FrameRate))}
			// Matroska's tag is the end, and beside it ffprobe may give the length of the whole file. Others
			// have only a length, which counts from the first picture.
			if length := seconds(stream.Duration); info.Video.End == 0 && length > 0 {
				info.Video.End = seconds(stream.Start) - seconds(p.Format.Start) + length
			}
		case stream.Type == "audio" && info.Audio == nil:
			info.Audio = &Audio{Codec: stream.Codec, Tag: audioTags[stream.Codec]}
		}
	}
	info.container = containerType(p.Format.Name, info)
	for _, chapter := range p.Chapters {
		start := seconds(chapter.Start)
		info.Chapters = append(info.Chapters, Chapter{Start: start, Title: strings.TrimSpace(chapter.Tags.Title)})
	}
	return info
}

func containerType(format string, info Info) string {
	kind := "video/"
	if info.Video == nil {
		kind = "audio/"
	}
	for name, container := range map[string]string{"matroska": "x-matroska", "mov": "mp4", "ogg": "ogg", "mp3": "mpeg",
		"flac": "flac", "wav": "wav", "aac": "aac"} {
		if first, _, _ := strings.Cut(format, ","); first == name {
			return kind + container
		}
	}
	return ""
}

func seconds(text string) time.Duration {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil || !(value > 0) || value > maxTime.Seconds() {
		return 0
	}
	return time.Duration(value * float64(time.Second))
}

func rate(text string) float64 {
	above, below, _ := strings.Cut(text, "/")
	frames, _ := strconv.ParseFloat(above, 64)
	per, _ := strconv.ParseFloat(below, 64)
	if result := frames / per; result >= 1 && result <= 480 {
		return result
	}
	return 30 // unknown, or a slide show
}

func depth(pixelFormat string) int {
	for _, bits := range []int{10, 12} {
		if strings.Contains(pixelFormat, "p"+strconv.Itoa(bits)) {
			return bits
		}
	}
	return 8
}

// ---- Names of codecs ----

// fitsMP4 are the codecs that browsers accept inside MP4.
var fitsMP4 = map[string]bool{"vp9": true, "av1": true, "h264": true, "hevc": true, "opus": true, "aac": true,
	"mp3": true, "flac": true, "ac3": true, "eac3": true}

var audioTags = map[string]string{"opus": "opus", "aac": "mp4a.40.2", "mp3": "mp3", "vorbis": "vorbis", "flac": "flac",
	"ac3": "ac-3", "eac3": "ec-3", "alac": "alac", "pcm_s16le": "1"}

var h264Profiles = map[string]string{"Constrained Baseline": "42E0", "Baseline": "4200", "Main": "4D40", "High": "6400", "High 10": "6E00"}

// vp9Levels are the largest frame and most pixels a second of each level.
var vp9Levels = []struct {
	level         int
	pixels, speed float64
}{
	{10, 36864, 829440}, {11, 73728, 2764800}, {20, 122880, 4608000}, {21, 245760, 9216000}, {30, 552960, 20736000},
	{31, 983040, 36864000}, {40, 2228224, 83558400}, {41, 2228224, 160432128}, {50, 8912896, 311951360},
	{51, 8912896, 588251136}, {52, 8912896, 1176502272}, {60, 35651584, 1176502272}, {61, 35651584, 2353004544},
}

func videoTag(codec, profile string, level, depth int, pixels, framesPerSecond float64) string {
	switch codec {
	case "vp8":
		return "vp8"
	case "vp9":
		number, _ := strconv.Atoi(strings.TrimPrefix(profile, "Profile "))
		// The file does not say its level, so work it out.
		fits := 62
		for _, candidate := range vp9Levels {
			if pixels <= candidate.pixels && pixels*framesPerSecond <= candidate.speed*1.01 {
				fits = candidate.level
				break
			}
		}
		return fmt.Sprintf("vp09.%02d.%d.%02d", number, fits, depth)
	case "av1":
		number := map[string]int{"High": 1, "Professional": 2}[profile]
		return fmt.Sprintf("av01.%d.%02dM.%02d", number, min(max(level, 0), 31), depth)
	case "h264":
		return fmt.Sprintf("avc1.%s%02X", cmp.Or(h264Profiles[profile], "6400"), min(max(level, 10), math.MaxUint8))
	case "hevc":
		number, compatible := 1, 6
		if profile == "Main 10" {
			number, compatible = 2, 4
		}
		return fmt.Sprintf("hvc1.%d.%d.L%d.B0", number, compatible, max(level, 30))
	}
	return ""
}

// ---- Remembering ----

// rememberedProbes is how many files' descriptions are kept. One is a few kilobytes.
const rememberedProbes = 200

// Prober remembers what files hold, since every piece of a video needs to know.
type Prober struct {
	Tools Tools
	mu    sync.Mutex
	known map[string]Info
}

// Open describes an open file. name tells files apart, and a file that changed is read again.
func (p *Prober) Open(ctx context.Context, name string, file *os.File) (Source, error) {
	status, err := file.Stat()
	if err != nil {
		return Source{}, err
	}
	key := fmt.Sprintf("%s\x00%d\x00%d", name, status.Size(), status.ModTime().UnixNano())
	p.mu.Lock()
	info, found := p.known[key]
	p.mu.Unlock()
	if !found {
		if info, err = p.Tools.Probe(ctx, file); err != nil {
			return Source{}, err
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.known == nil || len(p.known) >= rememberedProbes {
			p.known = map[string]Info{}
		}
		p.known[key] = info
	}
	return Source{File: file, Key: key, Info: info}, nil
}
