// Package ytdlp runs yt-dlp: it builds the arguments, reads progress and info JSON, collects the
// results and says what a failure means. yt-dlp handles hostile input, so it gets no shell, no
// configuration, no plugins, a minimal environment, only checked links, and only the egress proxy.
package ytdlp

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const (
	// interruptGrace is how long yt-dlp and ffmpeg get to finish their files after SIGINT.
	interruptGrace = 10 * time.Second
	// maxInfoBytes bounds the memory a probe can take. 10,000 flat entries need about 10 MB.
	maxInfoBytes = 128 << 20
	// maxStderrBytes keeps the end of the output, where the error is.
	maxStderrBytes = 64 << 10
	maxLineBytes   = 1 << 20
)

// Runner is one yt-dlp installation and its surroundings. It is a plain value: take a new one per
// job, so that a running job keeps the version it started with.
type Runner struct {
	Bin      string // yt-dlp executable
	FFmpeg   string // ffmpeg executable or its folder; empty finds it on PATH
	ProxyURL string // egress proxy with its credential; required
	CacheDir string // where yt-dlp remembers player code between runs; empty for no cache
	// ListOnly makes a probe read only the first entries of each list, such as each tab of a channel.
	// Zero reads all.
	ListOnly int

	grace time.Duration // zero means interruptGrace; tests shorten it
}

// Request is one download.
type Request struct {
	URL     string
	Dir     string // existing folder for this job alone. Reuse it to resume
	Profile model.Profile
	Cookies string // Netscape cookie file, or empty. yt-dlp gets a copy
}

// Version asks the executable which version it is.
func (r Runner) Version(ctx context.Context) (string, error) {
	out := limitedBuffer{limit: maxLineBytes}
	if err := r.run(ctx, invocation{args: []string{"--ignore-config", "--version"}, stdout: &out}); err != nil {
		return "", err
	}
	return strings.TrimSpace(out.data.String()), nil
}

// ---- Probe ----

// Probe finds out what a link is. A page that merely contains one video is reported as that video.
// A failure is an *Error, or ErrBadURL or ErrURLHasPassword for a link that was never tried.
func (r Runner) Probe(ctx context.Context, link string) (model.Probe, error) {
	return r.ProbeWithCookies(ctx, link, "")
}

// ProbeWithCookies is Probe for a site that needs a signed-in account.
func (r Runner) ProbeWithCookies(ctx context.Context, link, cookies string) (model.Probe, error) {
	asked, err := ParseURL(link)
	if err != nil {
		return model.Probe{}, err
	}
	found, warnings, err := r.fetchInfo(ctx, asked, cookies)
	if err != nil {
		return model.Probe{}, err
	}
	if found.isList() {
		only, single := found.onlyVideo()
		if !single {
			listing := found.listing(asked)
			return model.Probe{Listing: &listing}, nil
		}
		if !only.resolved() || !only.playable() {
			// A flat listing only names the video, so ask about it directly. Keep the link the entry
			// gave: the page that embeds it may hold nothing else worth knowing.
			entry, err := ParseURL(only.listingEntry().URL)
			if err != nil {
				return model.Probe{}, classify("ERROR: Unsupported URL: " + asked.Redacted())
			}
			asked = entry
			if only, warnings, err = r.fetchInfo(ctx, asked, cookies); err != nil {
				return model.Probe{}, err
			}
			if only.isList() {
				listing := only.listing(asked)
				return model.Probe{Listing: &listing}, nil
			}
		}
		found = only
	}
	media := found.media(asked)
	if !found.playable() && media.LiveStatus != model.LiveUpcoming {
		// --ignore-no-formats-error turned the reason into a warning.
		return model.Probe{}, classify(warnings)
	}
	return model.Probe{Media: &media}, nil
}

func (r Runner) fetchInfo(ctx context.Context, link *url.URL, cookies string) (info, string, error) {
	stdout := limitedBuffer{limit: maxInfoBytes}
	var warnings string
	err := r.run(ctx, invocation{
		args: r.probeArgs(link.String()), cookies: cookies, stdout: &stdout, said: &warnings,
	})
	if err != nil {
		return nil, "", err
	}
	if stdout.overflowed {
		return nil, "", &Error{Class: model.ErrUnsupported, Message: "This list is too long for dlish to read."}
	}
	found, err := parseInfo(stdout.data.Bytes())
	if err != nil {
		return nil, "", &Error{Class: model.ErrExtractor, Message: err.Error(), Raw: warnings, cause: err}
	}
	return found, warnings, nil
}

// ---- Download ----

// Download fetches one video into req.Dir and lists the files with their roles. onProgress may be
// nil; it is called from another goroutine but never concurrently, and must return quickly.
//
// Cancelling ctx asks yt-dlp to stop, then kills it. Partial files stay, and calling Download
// again with the same folder continues from them. A failure is an *Error.
func (r Runner) Download(ctx context.Context, req Request, onProgress func(model.Progress)) (Result, error) {
	link, err := ParseURL(req.URL)
	if err != nil {
		return Result{}, err
	}
	args, err := r.downloadArgs(req.Profile, link.String())
	if err != nil {
		return Result{}, err
	}
	if onProgress == nil {
		onProgress = func(model.Progress) {}
	}
	infoPath := filepath.Join(req.Dir, infoName)
	progress := &lineWriter{handle: func(line string) { reportProgress(line, onProgress) }}
	err = r.run(ctx, invocation{args: args, dir: req.Dir, cookies: req.Cookies, stdout: progress})
	if err != nil {
		_ = os.Remove(infoPath) // not scrubbed yet, and the next attempt writes it again
		return Result{}, err
	}
	if err := scrubInfoFile(infoPath); err != nil {
		return Result{}, localFailure(err)
	}
	result, err := collect(req.Dir)
	if err != nil {
		return Result{}, localFailure(err)
	}
	return result, nil
}

// withheld is yt-dlp saying that a site has subtitles which it did not hand over.
var withheld = regexp.MustCompile(`(?i)missing subtitles languages`)

// Subtitles fetches only the subtitles that req.Profile asks for into req.Dir, and lists them. None means that the
// video has none; whatever else kept them away is an error. Its folder must be empty, as a part of a subtitle
// left by an earlier run would pass for the whole.
func (r Runner) Subtitles(ctx context.Context, req Request) ([]File, error) {
	link, err := ParseURL(req.URL)
	if err != nil {
		return nil, err
	}
	args, err := r.subtitlesArgs(req.Profile, link.String())
	if err != nil {
		return nil, err
	}
	var warnings string
	if err := r.run(ctx, invocation{args: args, dir: req.Dir, cookies: req.Cookies, stdout: io.Discard, said: &warnings}); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(req.Dir)
	if err != nil {
		return nil, localFailure(fmt.Errorf("listing the download folder: %w", err))
	}
	var found []File
	for _, entry := range entries {
		if file, ok := identify(entry); ok && file.Role == RoleSubtitle {
			file.Path = filepath.Join(req.Dir, entry.Name())
			found = append(found, file)
		}
	}
	if len(found) == 0 && withheld.MatchString(warnings) {
		return nil, &Error{Class: model.ErrUnknown, Message: "The site did not say which subtitles this video has.", Raw: warnings}
	}
	return found, nil
}

// localFailure wraps a problem that came after yt-dlp succeeded.
func localFailure(err error) *Error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return &Error{Class: diskFull.class, Message: diskFull.message, Raw: err.Error(), cause: err}
	}
	return &Error{Class: model.ErrUnknown, Message: err.Error(), Raw: err.Error(), cause: err}
}

// reportProgress reads one line of output and ignores those that are not ours.
func reportProgress(line string, onProgress func(model.Progress)) {
	if data, found := strings.CutPrefix(line, downloadPrefix); found {
		update, err := parseInfo([]byte(data))
		if err != nil {
			return
		}
		file := path.Base(update.text("filename")) // "." when absent
		if roleOf(filepath.Ext(file)) == RoleSubtitle {
			return // subtitles come first and are tiny, so they would look like a finished download
		}
		onProgress(model.Progress{
			Stage:      "download",
			File:       file,
			Downloaded: int64(update.number("downloaded_bytes")),
			Total:      int64(update.number("total_bytes", "total_bytes_estimate")),
			Speed:      update.number("speed"),
			ETA:        time.Duration(update.number("eta")) * time.Second,
		})
		return
	}
	if strings.HasPrefix(line, postprocessPrefix) && strings.Contains(line, `"started"`) {
		onProgress(model.Progress{Stage: "merge"})
	}
}

// ---- Process ----

// invocation is what differs between runs.
type invocation struct {
	args    []string
	dir     string // working folder; empty for a scratch one
	cookies string
	stdout  io.Writer
	said    *string // receives the cleaned stderr of a successful run
}

// run executes yt-dlp in its own process group and turns a failure into an *Error.
func (r Runner) run(ctx context.Context, call invocation) error {
	if r.ProxyURL == "" {
		return errors.New("running yt-dlp: no egress proxy was given, and it must never run without one")
	}
	// Home and temporary files go to a folder that disappears with the run, cookies included.
	scratch, err := os.MkdirTemp("", "dlish-ytdlp-")
	if err != nil {
		return localFailure(fmt.Errorf("preparing to run yt-dlp: %w", err))
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	args := call.args
	if call.cookies != "" {
		jar, err := copyCookies(call.cookies, scratch)
		if err != nil {
			return localFailure(err)
		}
		args = append([]string{"--cookies", jar}, args...)
	}
	cmd := exec.CommandContext(ctx, r.Bin, args...)
	cmd.Dir = call.dir
	if cmd.Dir == "" {
		cmd.Dir = scratch
	}
	cmd.Env = r.environment(scratch)
	cmd.Stdin = strings.NewReader("--proxy \"" + r.ProxyURL + "\"\n")
	stderr := &tailBuffer{limit: maxStderrBytes}
	cmd.Stdout, cmd.Stderr = call.stdout, stderr

	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if syscall.Kill(-cmd.Process.Pid, syscall.SIGINT) != nil {
			return os.ErrProcessDone // it ended by itself in the meantime
		}
		return nil
	}
	cmd.WaitDelay = r.grace
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = interruptGrace
	}
	err = cmd.Run()
	if cmd.Process != nil {
		// After the grace period Go kills only yt-dlp itself; this takes ffmpeg and any other child.
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return r.outcome(ctx, err, stderr.String(), call.said)
}

// outcome interprets how the process ended.
func (r Runner) outcome(ctx context.Context, err error, stderr string, said *string) error {
	output := r.clean(stderr)
	if err == nil {
		if notAllowed.pattern.MatchString(output) {
			return classify(output) // ffmpeg left out a part and called the rest a success
		}
		if said != nil {
			*said = output
		}
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &Error{Class: model.ErrNetwork, Message: "The site took too long to answer.", Raw: output, cause: ctx.Err()}
	}
	if ctx.Err() != nil {
		return &Error{Class: model.ErrCancelled, Message: "Stopped.", Raw: output, cause: context.Cause(ctx)}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return localFailure(fmt.Errorf("running yt-dlp: %w", err))
	}
	if exit.ExitCode() == exitRefused {
		return &Error{Class: model.ErrNotLiveYet, Raw: output,
			Message: "This is a live stream that has not ended. dlish downloads the replay when it has."}
	}
	if output == "" {
		output = "yt-dlp ended with " + exit.Error()
	}
	return classify(output)
}

// clean removes the proxy credential, which yt-dlp can quote in connection errors, and the line it
// prints because its options come from standard input.
func (r Runner) clean(output string) string {
	if proxy, err := url.Parse(r.ProxyURL); err == nil {
		if secret, set := proxy.User.Password(); set && secret != "" {
			output = strings.ReplaceAll(output, secret, "xxxxx")
		}
	}
	var kept strings.Builder
	for line := range strings.Lines(output) {
		if !strings.HasPrefix(line, "Reading options from STDIN") {
			kept.WriteString(line)
		}
	}
	return strings.TrimSpace(kept.String())
}

// environment is everything yt-dlp can see. PATH finds deno and ffmpeg. The proxy variables cover
// ffmpeg when it only converts: a hostile file can be a playlist in disguise that names addresses.
func (r Runner) environment(home string) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + home,
		"LC_ALL=C.UTF-8",
		"http_proxy=" + r.ProxyURL,
		"https_proxy=" + r.ProxyURL,
		"HTTP_PROXY=" + r.ProxyURL,
		"HTTPS_PROXY=" + r.ProxyURL,
	}
}

// copyCookies gives the run its own jar, because yt-dlp writes changes back.
func copyCookies(source, dir string) (string, error) {
	data, err := os.ReadFile(source)
	if err != nil {
		return "", fmt.Errorf("reading cookies: %w", err)
	}
	jar := filepath.Join(dir, "cookies.txt")
	if err := os.WriteFile(jar, data, 0o600); err != nil {
		return "", fmt.Errorf("copying cookies: %w", err)
	}
	return jar, nil
}

// ---- Output ----

// limitedBuffer stops storing at its limit but keeps accepting, so the process does not block.
// The buffer is a field, not embedded: its ReadFrom would let os/exec go round the limit.
type limitedBuffer struct {
	data       bytes.Buffer
	limit      int
	overflowed bool
}

func (b *limitedBuffer) Write(data []byte) (int, error) {
	if b.data.Len()+len(data) > b.limit {
		b.overflowed = true
		return len(data), nil
	}
	return b.data.Write(data)
}

// tailBuffer keeps the last limit bytes.
type tailBuffer struct {
	data  []byte
	limit int
}

func (b *tailBuffer) Write(data []byte) (int, error) {
	b.data = append(b.data, data...)
	if extra := len(b.data) - b.limit; extra > 0 {
		b.data = append(b.data[:0], b.data[extra:]...)
	}
	return len(data), nil
}

func (b *tailBuffer) String() string { return strings.ToValidUTF8(string(b.data), "") }

// lineWriter calls handle for each complete line. A line over maxLineBytes is dropped.
type lineWriter struct {
	handle  func(line string)
	pending []byte
}

func (w *lineWriter) Write(data []byte) (int, error) {
	written := len(data)
	for {
		line, rest, complete := bytes.Cut(data, []byte{'\n'})
		if len(w.pending)+len(line) <= maxLineBytes {
			w.pending = append(w.pending, line...)
		}
		if !complete {
			return written, nil
		}
		w.handle(strings.TrimSuffix(string(w.pending), "\r"))
		w.pending = w.pending[:0]
		data = rest
	}
}
