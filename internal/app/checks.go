// What must be true before dlish starts, each with a message that says what to do.
package app

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// tools are the programs dlish runs.
type tools struct{ ffmpeg, ffprobe, ytdlp string }

// javaScriptRuntimes are those yt-dlp can use, which YouTube needs.
var javaScriptRuntimes = []string{"deno", "node", "bun", "qjs"}

func findTools() (tools, error) {
	var found tools
	var err error
	if found.ffmpeg, err = exec.LookPath("ffmpeg"); err != nil {
		return found, errors.New("ffmpeg was not found on PATH. Install ffmpeg, or use the dlish container image, which has it")
	}
	if found.ffprobe, err = exec.LookPath("ffprobe"); err != nil {
		return found, errors.New("ffprobe was not found on PATH. It normally comes with ffmpeg: install the full ffmpeg package")
	}
	if found.ytdlp, err = exec.LookPath("yt-dlp"); err != nil {
		return found, errors.New("yt-dlp was not found on PATH. Install yt-dlp, or use the dlish container image, which has it")
	}
	if found.ytdlp, err = filepath.Abs(found.ytdlp); err != nil {
		return found, fmt.Errorf("finding yt-dlp: %w", err)
	}
	for _, name := range javaScriptRuntimes {
		if _, err := exec.LookPath(name); err == nil {
			return found, nil
		}
	}
	slog.Warn("no JavaScript runtime was found, so YouTube will offer few formats or none. Install deno")
	return found, nil
}

// checkFolder creates a folder if needed and proves dlish can write there.
func checkFolder(path, variable string) error {
	err := os.MkdirAll(path, 0o755)
	if err == nil {
		var probe *os.File
		if probe, err = os.CreateTemp(path, ".dlish-check-*"); err == nil {
			err = errors.Join(probe.Close(), os.Remove(probe.Name()))
		}
	}
	if err != nil {
		return fmt.Errorf("dlish runs as user %d, group %d, and cannot write to %s: %w. Give that user write access, or set %s to another folder",
			os.Getuid(), os.Getgid(), path, err, variable)
	}
	return nil
}

// lock keeps a second dlish away from the same configuration, where it would take over the first
// one's running downloads. The system releases it when the process ends, however that happens.
func lock(dir string) (release func(), err error) {
	file, err := os.OpenFile(filepath.Join(dir, "dlish.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("locking the configuration: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("another dlish is already using %s. Stop it first, or set DLISH_CONFIG_DIR to another folder", dir)
		}
		return nil, fmt.Errorf("locking %s: %w", dir, err)
	}
	return func() { _ = file.Close() }, nil
}
