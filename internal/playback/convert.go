// Conversion to H.264 and AAC, the last resort, which every browser plays. It is the one expensive thing
// in this package, so there is one at a time, on half the cores, and only while someone watches.
package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"
)

const (
	pieceLength = 4 * time.Second
	// shortestRest is what a last piece must hold at least; anything less belongs to the one before. Music
	// can only be cut about once a second, so a shorter piece might never come.
	shortestRest = 1500 * time.Millisecond
	// piecesAhead is how far a conversion runs in front of the viewer: two minutes.
	piecesAhead = 30
	// worthWaiting is how far ahead of the conversion a viewer may ask without it starting afresh there.
	worthWaiting = 5
	// idleLimit ends a conversion nobody has asked anything of. A player that is playing asks every few
	// seconds, and one that was paused starts it again.
	idleLimit = 30 * time.Second
	// maxCache bounds the finished pieces on disk, about 25 minutes at the highest quality.
	maxCache = 1 << 30
	// minFree is left alone, because dlish's database is usually on the same disk.
	minFree = 1 << 30

	// maxRate keeps the work low enough to keep up with the viewer. 60 pictures a second become 30.
	maxRate = 31

	// timeSlack is how much earlier than its piece a frame's time may be written, through rounding.
	timeSlack = 100 * time.Millisecond

	stopLimit = 3 * time.Second
)

var (
	// ErrNoPiece means the video has no such piece.
	ErrNoPiece = errors.New("the video ends before that")
	// ErrCacheFull means there is no room for converted pieces.
	ErrCacheFull = errors.New("the disk with dlish's settings is almost full, so there is no room to convert this video for your browser")
	// ErrEnded means a conversion was stopped on purpose, and nobody needs to hear of it.
	ErrEnded   = errors.New("the conversion was stopped")
	errLeft    = fmt.Errorf("%w: the viewer left", ErrEnded)
	errIdle    = fmt.Errorf("%w: nobody was watching", ErrEnded)
	errMoved   = fmt.Errorf("%w: the viewer moved to another place", ErrEnded)
	errStopped = fmt.Errorf("%w: dlish is stopping", ErrEnded)
)

// BusyError means someone else's conversion is running.
type BusyError struct{ Title string }

func (e *BusyError) Error() string {
	return fmt.Sprintf("another screen is converting “%s”, and dlish converts one video at a time", e.Title)
}

// Viewer is one page that plays one video. Its ID tells two pages apart.
type Viewer struct {
	ID    string
	Item  int64
	Title string // of the video, for whoever has to wait
}

// Converter makes and keeps converted pieces.
type Converter struct {
	tools Tools
	dir   string

	mu      sync.Mutex
	running *conversion
	stopped bool
	pieces  map[pieceID]*piece
	size    int64
	files   int // names files in dir
}

type pieceID struct {
	source string
	n      int // headerPiece for the header
}

const headerPiece = -1

type piece struct {
	path  string
	size  int64
	asked time.Time
}

// conversion is one run of ffmpeg. The Converter's mu guards its fields.
type conversion struct {
	viewer  Viewer
	source  string
	cancel  context.CancelCauseFunc
	next    int       // the piece being made
	wanted  int       // the furthest piece asked for
	asked   time.Time // when a piece was last asked for
	waiting int       // requests that wait now
	err     error     // set before ended is closed
	changed chan struct{}
	ended   chan struct{}
}

// NewConverter keeps its pieces in dir, which it empties first: they are worth nothing after a restart.
func NewConverter(tools Tools, dir string) (*Converter, error) {
	if err := os.RemoveAll(dir); err != nil {
		return nil, fmt.Errorf("clearing converted video: %w", err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("making room for converted video: %w", err)
	}
	return &Converter{tools: tools, dir: dir, pieces: map[pieceID]*piece{}}, nil
}

// ConvertType is the media type of every conversion.
func (i Info) ConvertType() string {
	if i.Video == nil {
		return `audio/mp4; codecs="mp4a.40.2"`
	}
	return `video/mp4; codecs="avc1.64002A, mp4a.40.2"`
}

// convertPieces is how many pieces a conversion has. It is at least one.
func (i Info) convertPieces() int {
	return max(1, int((i.Duration+pieceLength-shortestRest)/pieceLength))
}

// ConvertPlaylist lists the converted pieces for a player, before any of them exists. The player means to
// start at this time, and its request for the header says so, or a conversion would start at the
// beginning for nothing.
func (i Info) ConvertPlaylist(at time.Duration) string {
	lengths := slices.Repeat([]time.Duration{pieceLength}, i.convertPieces())
	lengths[len(lengths)-1] = i.Duration - time.Duration(len(lengths)-1)*pieceLength
	from := min(max(int(at/pieceLength), 0), len(lengths)-1)
	return playlist(lengths, HeaderName+"?"+FromKey+"="+strconv.Itoa(from), min(at, i.Duration))
}

// Header returns what a player needs before any piece. The caller closes the file. If a conversion must
// start for it, that starts at piece from, because a player asks for that one next.
func (c *Converter) Header(ctx context.Context, source Source, viewer Viewer, from int) (*os.File, error) {
	return c.get(ctx, source, viewer, headerPiece, min(from, source.Info.convertPieces()-1))
}

// Piece returns one converted piece, and waits for it to be made if need be. The caller closes the file.
func (c *Converter) Piece(ctx context.Context, source Source, viewer Viewer, n int) (*os.File, error) {
	if n >= source.Info.convertPieces() {
		return nil, ErrNoPiece
	}
	return c.get(ctx, source, viewer, n, n)
}

// get returns piece n. from is where to start a conversion that makes it.
func (c *Converter) get(ctx context.Context, source Source, viewer Viewer, n, from int) (*os.File, error) {
	for {
		c.mu.Lock()
		if made := c.pieces[pieceID{source.Key, n}]; made != nil {
			defer c.mu.Unlock()
			made.asked = time.Now()
			if run := c.running; run != nil && run.viewer.ID == viewer.ID && run.source == source.Key {
				run.ask(n)
			}
			return os.Open(made.path)
		}
		run, err := c.runFor(source, viewer, from)
		if err != nil {
			c.mu.Unlock()
			return nil, err
		}
		run.ask(n)
		run.waiting++
		changed := run.changed
		c.mu.Unlock()

		select {
		case <-changed:
		case <-run.ended:
		case <-ctx.Done():
		}
		c.mu.Lock()
		run.waiting--
		run.asked = time.Now()
		done, failed := c.pieces[pieceID{source.Key, n}] != nil, run.err
		c.mu.Unlock()
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !done && failed != nil:
			return nil, failed
		}
	}
}

// ask notes that piece n is wanted. The caller holds mu.
func (r *conversion) ask(n int) {
	r.asked = time.Now()
	r.wanted = max(r.wanted, n)
	r.announce()
}

// announce wakes everyone who waits for a change. The caller holds mu.
func (r *conversion) announce() {
	close(r.changed)
	r.changed = make(chan struct{})
}

// runFor returns a conversion that will reach piece n, starting one if none will. The caller holds mu.
func (c *Converter) runFor(source Source, viewer Viewer, n int) (*conversion, error) {
	if c.stopped {
		return nil, errStopped
	}
	if run := c.running; run != nil {
		if run.viewer.ID != viewer.ID {
			return nil, &BusyError{Title: run.viewer.Title}
		}
		if run.source == source.Key && n >= run.next && n <= run.next+worthWaiting {
			return run, nil
		}
		c.end(run, errMoved)
	}
	if err := c.checkRoom(); err != nil {
		return nil, err
	}
	// The run outlives the request that started it, so it needs a file of its own.
	file, err := reopen(source.File)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	run := &conversion{viewer: viewer, source: source.Key, cancel: cancel, next: n, wanted: n,
		asked: time.Now(), changed: make(chan struct{}), ended: make(chan struct{})}
	c.running = run
	own := source
	own.File = file
	go c.watch(ctx, run)
	go c.work(ctx, run, own, n)
	return run, nil
}

// end takes a conversion off its place at once, and stops it. The caller holds mu.
func (c *Converter) end(run *conversion, why error) {
	run.cancel(why)
	if c.running == run {
		c.running = nil
	}
}

// Leave ends a viewer's conversion of a video, because its page was closed or no longer needs it. The page
// may already have begun with the next video, which goes on.
func (c *Converter) Leave(viewer string, item int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if run := c.running; run != nil && run.viewer.ID == viewer && run.viewer.Item == item {
		c.end(run, errLeft)
	}
}

// Close ends any conversion and waits a moment for ffmpeg to be gone.
func (c *Converter) Close() {
	c.mu.Lock()
	c.stopped = true
	run := c.running
	if run != nil {
		c.end(run, errStopped)
	}
	c.mu.Unlock()
	if run == nil {
		return
	}
	select {
	case <-run.ended:
	case <-time.After(stopLimit):
		slog.Warn("a conversion did not stop in time")
	}
}

// watch ends a conversion that nobody asks anything of.
func (c *Converter) watch(ctx context.Context, run *conversion) {
	ticker := time.NewTicker(idleLimit / 10)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		if run.waiting == 0 && time.Since(run.asked) > idleLimit {
			c.end(run, errIdle)
		}
		c.mu.Unlock()
	}
}

// ---- The run ----

func (c *Converter) work(ctx context.Context, run *conversion, source Source, from int) {
	err := c.convert(ctx, run, source, from)
	_ = source.File.Close()
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	} else if err != nil {
		slog.Warn("converting a video", "error", err)
	}
	if err == nil {
		err = ErrNoPiece // whoever still waits asked for more than there is
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	run.err = err
	c.end(run, err)
	close(run.ended)
}

func (c *Converter) convert(ctx context.Context, run *conversion, source Source, from int) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	start := time.Duration(from) * pieceLength
	cmd := command(ctx, c.tools.FFmpeg, source.File, convertInput(start), convertOutput(source.Info, start))
	var stderr said
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := startOnHalf(cmd); err != nil {
		return fmt.Errorf("starting ffmpeg: %w", err)
	}
	err = c.collect(ctx, run, newBoxReader(pipe), from, source.Info.convertPieces()-1)
	if err != nil {
		cancel()
	}
	if ended := cmd.Wait(); err == nil && ended != nil || errors.Is(err, io.ErrUnexpectedEOF) {
		return stderr.explain(errors.Join(err, ended))
	}
	return err
}

// collect cuts ffmpeg's stream into pieces and stores them. While it waits for the viewer to catch up it
// reads nothing, and so ffmpeg stops too. The piece called last takes everything that is left.
func (c *Converter) collect(ctx context.Context, run *conversion, boxes *boxReader, n, last int) error {
	header, err := boxes.header()
	if err != nil {
		return err
	}
	if err := c.store(run, headerPiece, header); err != nil {
		return err
	}
	var content []byte
	for {
		fragment, start, err := boxes.fragment()
		if errors.Is(err, io.EOF) {
			if len(content) > 0 {
				return c.store(run, n, content)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if len(content) > 0 && n < last && start+timeSlack >= time.Duration(n+1)*pieceLength {
			if err := c.store(run, n, content); err != nil {
				return err
			}
			content = nil
			n = min(int((start+timeSlack)/pieceLength), last)
			if err := c.waitForViewer(ctx, run, n); err != nil {
				return err
			}
		}
		if len(content)+len(fragment) > maxBox {
			return errors.New("a converted piece is too large")
		}
		content = append(content, fragment...)
	}
}

func (c *Converter) waitForViewer(ctx context.Context, run *conversion, n int) error {
	for {
		c.mu.Lock()
		isNear, changed := n <= run.wanted+piecesAhead, run.changed
		c.mu.Unlock()
		if isNear {
			return ctx.Err()
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

func convertInput(start time.Duration) []string {
	return []string{"-nostdin", "-threads", strconv.Itoa(halfOfCores()), "-ss", inSeconds(start)}
}

func convertOutput(info Info, start time.Duration) []string {
	args := []string{"-map_metadata", "-1", "-map_chapters", "-1", "-map", "0:a:0?", "-c:a", "aac", "-ac", "2", "-b:a", "160k"}
	flags := "empty_moov+default_base_moof+frag_discont+skip_trailer"
	if info.Video == nil {
		// Silence fills whatever the sound lacks of the length the file claims, or its last pieces would never come.
		if info.Duration > start {
			args = append(args, "-af", "apad", "-t", inSeconds(info.Duration-start))
		}
		args = append(args, "-frag_duration", "1000000")
	} else {
		flags += "+frag_keyframe"
		// An even number of pictures a second, repeated where the video has none, gives every piece its key
		// frame. The last is repeated until the sound ends as well; -t stops that.
		rate := info.Video.Rate / math.Ceil(info.Video.Rate/maxRate)
		steps := fmt.Sprintf("fps=%.4f:start_time=0,tpad=stop=-1:stop_mode=clone,", rate)
		// The shorter side at most 1080 and never enlarged, with the even sizes H.264 needs.
		size := `scale=w='if(gt(iw,ih),-2,2*trunc(min(1080,iw)/2))':h='if(gt(iw,ih),2*trunc(min(1080,ih)/2),-2)'`
		picture := []string{"-map", "0:v:0", "-vf", steps + size + ",format=yuv420p"}
		if info.pictureIsOver(start) {
			// There is no last picture to repeat. Without any, ffmpeg leaves the picture out and gets the times wrong.
			black := fmt.Sprintf("color=c=black:s=%dx%d:r=%.4f,", info.Video.Width, info.Video.Height, rate)
			picture = []string{"-filter_complex", black + size + ",format=yuv420p[black]", "-map", "[black]"}
		}
		args = append(args, picture...)
		args = append(args, "-t", inSeconds(info.Duration-start), "-c:v", "libx264", "-preset", "veryfast", "-crf", "23", "-maxrate", "6M", "-bufsize", "12M",
			"-threads", strconv.Itoa(halfOfCores()), "-sc_threshold", "0", "-g", "100000",
			// Without B-frames a fragment's time is that of its first picture, at any rate, and so the time to cut at.
			"-bf", "0",
			"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", int(pieceLength/time.Second)))
	}
	if start > 0 {
		// Otherwise ffmpeg moves the first time to zero. At the very start that is right, since AAC begins a
		// moment before the picture and a time cannot be negative.
		args = append(args, "-output_ts_offset", inSeconds(start), "-avoid_negative_ts", "disabled")
	}
	if info.Video != nil && info.Video.End > 0 && info.Video.End+time.Second < info.Duration {
		// Else ffmpeg writes sound without its picture once that is 10 seconds behind, as happens where the
		// picture ends first. The sound would then be in the wrong piece. Never for other videos: where the
		// sound ends first, ffmpeg would convert all the rest before it gives out another piece.
		args = append(args, "-max_interleave_delta", "0")
	}
	return append(args, "-f", "mp4", "-movflags", flags, "pipe:1")
}

// pictureIsOver says whether only sound is left at a time. From the start there is always a picture, be it
// a single one.
func (i Info) pictureIsOver(at time.Duration) bool {
	twoPictures := time.Duration(2 / i.Video.Rate * float64(time.Second))
	return at > 0 && i.Video.End > 0 && at+twoPictures > i.Video.End
}

// ---- The cache ----

func (c *Converter) checkRoom() error { return checkRoom(c.dir) }

// checkRoom is ErrCacheFull if the disk that dir is on has no room to spare.
func checkRoom(dir string) error {
	var disk syscall.Statfs_t
	if err := syscall.Statfs(dir, &disk); err != nil {
		return fmt.Errorf("looking for room for converted video: %w", err)
	}
	if disk.Bavail*uint64(disk.Bsize) < minFree {
		return ErrCacheFull
	}
	return nil
}

// store writes a piece, which whoever waits may then have, and makes room by dropping the pieces nobody
// has asked for the longest.
func (c *Converter) store(run *conversion, n int, content []byte) error {
	c.mu.Lock()
	c.files++
	path := filepath.Join(c.dir, strconv.Itoa(c.files))
	c.mu.Unlock()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		_ = os.Remove(path)
		if errors.Is(err, syscall.ENOSPC) {
			return ErrCacheFull
		}
		return fmt.Errorf("storing converted video: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	id := pieceID{run.source, n}
	c.drop(id)
	c.pieces[id] = &piece{path: path, size: int64(len(content)), asked: time.Now()}
	c.size += int64(len(content))
	for c.size > maxCache {
		var oldest pieceID
		for other, candidate := range c.pieces {
			if known := c.pieces[oldest]; other.n != headerPiece && (known == nil || candidate.asked.Before(known.asked)) {
				oldest = other
			}
		}
		if oldest == id || c.pieces[oldest] == nil {
			break
		}
		c.drop(oldest)
	}
	if n != headerPiece {
		run.next = n + 1
	}
	run.announce()
	return c.checkRoom()
}

// drop deletes a piece. Someone who is reading it can go on. The caller holds mu.
func (c *Converter) drop(id pieceID) {
	if old := c.pieces[id]; old != nil {
		c.size -= old.size
		delete(c.pieces, id)
		_ = os.Remove(old.path)
	}
}
