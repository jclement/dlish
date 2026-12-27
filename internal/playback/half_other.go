//go:build !linux

package playback

import "os/exec"

// startOnHalf only starts the command: dlish ships for Linux, and elsewhere ffmpeg's own limits must do.
func startOnHalf(cmd *exec.Cmd) error { return cmd.Start() }
