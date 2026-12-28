package playback

import (
	"os/exec"
	"runtime"

	"golang.org/x/sys/unix"
)

// startOnHalf starts a command that may use half of dlish's processors at most. ffmpeg's own thread
// limits are per step, and decoding, scaling and encoding at once would use more than that.
func startOnHalf(cmd *exec.Cmd) error {
	result := make(chan error, 1)
	go func() {
		// A new process gets the processors of the thread that starts it, so narrow this thread for a
		// moment. If it cannot be widened again it stays locked, and ends with this goroutine.
		runtime.LockOSThread()
		var all, half unix.CPUSet
		if unix.SchedGetaffinity(0, &all) == nil {
			for cpu, left := 0, max(1, all.Count()/2); left > 0; cpu++ {
				if all.IsSet(cpu) {
					half.Set(cpu)
					left--
				}
			}
			_ = unix.SchedSetaffinity(0, &half)
		}
		err := cmd.Start()
		if all.Count() == 0 || unix.SchedSetaffinity(0, &all) == nil {
			runtime.UnlockOSThread()
		}
		result <- err
	}()
	return <-result
}
