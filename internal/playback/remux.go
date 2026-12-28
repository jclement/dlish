// The file's own streams in MP4 pieces, for browsers that know the codecs but not the container.
package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

const (
	// shortestPiece joins key frames that are close together, so that a piece is worth a request.
	shortestPiece = 4 * time.Second
	remuxAtOnce   = 4
	// maxSpools is how many viewers may be behind with their piece at once. Each keeps one on the disk.
	maxSpools = 32
	// seekMargin undoes what ffmpeg does for a video with B-frames: it aims 3/23 of a second before the
	// place it was given, in case a file is indexed by decoding times. Ours are not, so that would land on
	// the key frame before the one meant.
	seekMargin = 3*time.Second/23 + 2*time.Millisecond
)

// joinShort picks the key frames where pieces start.
func joinShort(keyframes []time.Duration) []time.Duration {
	if len(keyframes) == 0 {
		return nil
	}
	starts := []time.Duration{0}
	for _, at := range keyframes {
		if at-starts[len(starts)-1] >= shortestPiece {
			starts = append(starts, at)
		}
	}
	return starts
}

// RemuxPlaylist lists the repackaged pieces for a player.
func (i Info) RemuxPlaylist() string {
	lengths := make([]time.Duration, len(i.pieces))
	for n, start := range i.pieces {
		end := i.Duration
		if n+1 < len(i.pieces) {
			end = i.pieces[n+1]
		}
		lengths[n] = max(end-start, time.Millisecond)
	}
	return playlist(lengths, HeaderName, 0)
}

// playlist is an HLS playlist of a finished video, with the names pieceName gives. A player begins at this
// time by itself, without asking for the start first.
func playlist(lengths []time.Duration, header string, at time.Duration) string {
	longest := time.Second
	for _, length := range lengths {
		longest = max(longest, length)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-INDEPENDENT-SEGMENTS\n"+
		"#EXT-X-TARGETDURATION:%d\n#EXT-X-MAP:URI=%q\n", int64((longest+time.Second-1)/time.Second), header)
	if at > 0 {
		fmt.Fprintf(&text, "#EXT-X-START:TIME-OFFSET=%.3f,PRECISE=YES\n", at.Seconds())
	}
	for n, length := range lengths {
		fmt.Fprintf(&text, "#EXTINF:%.3f,\n%s\n", length.Seconds(), pieceName(n))
	}
	text.WriteString("#EXT-X-ENDLIST\n")
	return text.String()
}

// Names in a playlist.
const (
	PlaylistName = "index.m3u8"
	HeaderName   = "header.mp4"
	pieceSuffix  = ".m4s"
	// FromKey is the query of a header's address that says which piece will be asked for next.
	FromKey = "from"
)

func pieceName(n int) string { return strconv.Itoa(n) + pieceSuffix }

// PieceNumber reads the number from a piece's name.
func PieceNumber(name string) (n int, ok bool) {
	digits, found := strings.CutSuffix(name, pieceSuffix)
	n, err := strconv.Atoi(digits)
	return n, found && err == nil && n >= 0 && pieceName(n) == name
}

// Remuxer repackages. The zero value is not ready: use NewRemuxer.
type Remuxer struct {
	tools  Tools
	dir    string
	places chan struct{}
	spools chan struct{}
}

// NewRemuxer returns a Remuxer that runs a few programs at a time at most. It uses dir for a moment, for
// what a viewer does not take as fast as it is made.
func NewRemuxer(tools Tools, dir string) *Remuxer {
	return &Remuxer{tools: tools, dir: dir, places: make(chan struct{}, remuxAtOnce), spools: make(chan struct{}, maxSpools)}
}

// Header writes what a player needs before any piece.
func (r *Remuxer) Header(ctx context.Context, source Source, to io.Writer) error {
	var header []byte
	err := r.run(ctx, source, 0, func(made []byte, _ io.Reader) error {
		header = made
		return errEnough
	})
	if err != nil {
		return err
	}
	_, err = to.Write(header)
	return err
}

// errEnough says that the rest of ffmpeg's output is not wanted. It must then be stopped: with nobody
// reading, it would wait forever to write.
var errEnough = errors.New("no more is wanted")

// Piece writes one piece. An error after the first write leaves it cut off, and the caller must not
// let that pass for a whole one.
//
// The viewer gets it while it is made, but ffmpeg never waits for the viewer. Otherwise a few on slow lines
// would hold every place, and everyone else would wait for them.
func (r *Remuxer) Piece(ctx context.Context, source Source, n int, to io.Writer) error {
	if checkRoom(r.dir) != nil {
		return r.piece(ctx, source, n, to) // slower for others, but it plays
	}
	select {
	case r.spools <- struct{}{}:
		defer func() { <-r.spools }()
	default: // ordinary viewers never come to this
		return r.piece(ctx, source, n, to)
	}
	made, err := newSpool(r.dir)
	if err != nil {
		return fmt.Errorf("making room for a piece: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		made.finish(r.piece(ctx, source, n, made))
	}()
	// The source and the spool are in use until the run has ended.
	defer func() {
		cancel()
		<-ended
		_ = made.file.Close()
	}()
	return made.copyTo(ctx, to)
}

func (r *Remuxer) piece(ctx context.Context, source Source, n int, to io.Writer) error {
	return r.run(ctx, source, n, func(_ []byte, rest io.Reader) error {
		sent, err := io.Copy(to, rest)
		if err == nil && sent == 0 {
			err = io.ErrUnexpectedEOF
		}
		return err
	})
}

// run holds one of the places for as long as ffmpeg runs.
func (r *Remuxer) run(ctx context.Context, source Source, n int, use func(header []byte, rest io.Reader) error) error {
	if n >= len(source.Info.pieces) {
		return fmt.Errorf("piece %d of %d: %w", n, len(source.Info.pieces), ErrNoPiece)
	}
	select {
	case r.places <- struct{}{}:
		defer func() { <-r.places }()
	case <-ctx.Done():
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := command(ctx, r.tools.FFmpeg, source.File, remuxInput(source.Info, n), remuxOutput(source.Info, n))
	var stderr said
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("starting ffmpeg: %w", err)
	}
	boxes := newBoxReader(pipe)
	header, err := boxes.header()
	if err == nil {
		err = use(header, boxes.from)
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) { // it ended by itself, too early
		return stderr.explain(errors.Join(io.ErrUnexpectedEOF, cmd.Wait()))
	}
	if err != nil {
		cancel()
	}
	if errors.Is(err, errEnough) {
		_ = cmd.Wait() // it was killed
		return nil
	}
	if ended := cmd.Wait(); err == nil || ctx.Err() == nil {
		if ended != nil {
			return stderr.explain(ended)
		}
	}
	return err
}

func remuxInput(info Info, n int) []string {
	args := []string{"-nostdin"}
	if n > 0 {
		at := info.pieces[n]
		if info.Video != nil && info.Video.IsReordered {
			at += seekMargin
		}
		// Without -seek_timestamp, an older ffmpeg (seen with 6.0) first adds the time the file starts at, which may be a
		// moment below zero, and then lands one key frame too early.
		args = append(args, "-seek_timestamp", "1", "-ss", inSeconds(at))
	}
	return append(args, "-copyts")
}

func remuxOutput(info Info, n int) []string {
	args := []string{"-map", "0:v:0", "-map", "0:a:0?", "-c", "copy", "-map_metadata", "-1", "-map_chapters", "-1"}
	if n+1 < len(info.pieces) {
		args = append(args, "-to", inSeconds(info.pieces[n+1]))
	}
	if info.Video.Codec == "hevc" {
		args = append(args, "-tag:v", "hvc1") // Safari refuses ffmpeg's usual choice
	}
	// frag_discont keeps the video's own times, although each piece comes from a run of its own.
	return append(args, "-avoid_negative_ts", "disabled", "-strict", "-1",
		"-f", "mp4", "-movflags", "empty_moov+default_base_moof+frag_discont+skip_trailer", "pipe:1")
}

func inSeconds(at time.Duration) string { return strconv.FormatFloat(at.Seconds(), 'f', 3, 64) }
