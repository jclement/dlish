// Package playback makes filed videos playable in a browser. It finds out what a file holds, and offers
// it in three ways: the file itself, the same streams repackaged as MP4, and a conversion to H.264.
//
// Both of the latter are cut into pieces that can be asked for in any order, so seeking never waits
// for what lies before. A repackaged piece is made by a short run of ffmpeg of its own and nothing is
// kept. Conversion is expensive, so one longer run feeds a small cache; see Converter.
//
// Filed media came from the internet. ffmpeg gets it as an open file and may open nothing else: no other
// file, no address, and only the formats dlish files.
package playback

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
)

const (
	// inputFD is the media file in ffmpeg's process: the first after standard input, output and error.
	inputFD = "3"
	// formats are those that yt-dlp is allowed to give ffmpeg, without playlists, and with the containers
	// of filed music. None of them opens another file or address.
	formats = "matroska,mov,mpegts,aac,mp3,ac3,eac3,ogg,flac,wav"

	probeLimit = 30 * time.Second
	killWait   = 2 * time.Second
	maxSaid    = 4 << 10
	maxProbe   = 8 << 20
)

// ErrUnplayable means ffmpeg could not make sense of the file.
var ErrUnplayable = errors.New("ffmpeg cannot read this file")

// ErrDamaged comes with ErrUnplayable if the file itself is at fault. Without it the disk may be, or time ran
// out, and another try may work.
var ErrDamaged = errors.New("it is damaged or not a video")

// invalidData is what ffmpeg says of such a file.
const invalidData = "Invalid data found when processing input"

// Tools are the programs this package runs, as absolute paths.
type Tools struct{ FFmpeg, FFprobe string }

// Source is an open file and what is known about it. Whoever opened the file closes it.
type Source struct {
	File *os.File
	Key  string // changes when the file does
	Info Info
}

// halfOfCores is how many threads a conversion may use. The other half is for downloads and filing.
func halfOfCores() int { return max(1, runtime.NumCPU()/2) }

// command prepares ffmpeg or ffprobe to read file as inputArgs says. It runs below everything else in
// priority, in a process group of its own, and ends with ctx.
func command(ctx context.Context, bin string, file *os.File, before, after []string) *exec.Cmd {
	args := append([]string{"-n", "10", bin, "-v", "error"}, before...)
	args = append(args, "-protocol_whitelist", "fd", "-format_whitelist", formats, "-fd", inputFD, "-i", "fd:")
	// ffmpeg reads from where the last reader of this open file stopped. A failure to go back shows itself
	// as a file ffmpeg cannot read.
	_, _ = file.Seek(0, io.SeekStart)
	cmd := exec.CommandContext(ctx, "nice", append(args, after...)...)
	cmd.ExtraFiles = []*os.File{file}
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LC_ALL=C"}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) != nil {
			return os.ErrProcessDone
		}
		return nil
	}
	// A process that waits for a network share that is gone cannot be killed. Do not wait with it.
	cmd.WaitDelay = killWait
	return cmd
}

// reopen gives a longer run a hold on the file that does not end with the request.
func reopen(file *os.File) (*os.File, error) {
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	fd, err := syscall.Dup(int(file.Fd()))
	if err != nil {
		return nil, fmt.Errorf("keeping the file open: %w", err)
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), file.Name()), nil
}

// said keeps the start of what a program wrote to standard error, where ffmpeg names the cause.
type said struct{ bytes.Buffer }

func (s *said) Write(text []byte) (int, error) {
	if room := maxSaid - s.Len(); room > 0 {
		s.Buffer.Write(text[:min(room, len(text))])
	}
	return len(text), nil
}

func (s *said) explain(err error) error {
	text := strings.TrimSpace(s.String())
	if strings.Contains(text, invalidData) {
		return fmt.Errorf("%w: %w: %w: %s", ErrUnplayable, ErrDamaged, err, text)
	}
	if text != "" {
		return fmt.Errorf("%w: %w: %s", ErrUnplayable, err, text)
	}
	return fmt.Errorf("%w: %w", ErrUnplayable, err)
}

// output runs a command that prints a little.
func output(cmd *exec.Cmd) ([]byte, error) {
	var stderr said
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	content, readErr := io.ReadAll(io.LimitReader(pipe, maxProbe))
	if err := cmd.Wait(); err != nil {
		return nil, stderr.explain(err)
	}
	return content, readErr
}
