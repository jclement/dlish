package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/updater"
	"github.com/jclement/dlish/internal/ytdlp"
)

// A test here runs dlish's queue in a second process, which kills itself at a chosen moment with the
// one signal nothing can handle. Then this process takes over, as the next start would.
const (
	crashDir = "DLISH_TEST_CRASH_DIR"
	crashBin = "DLISH_TEST_CRASH_BIN"
	crashAt  = "DLISH_TEST_CRASH_AT" // a stage and how often it was reached, such as "journal 2"
)

func TestMain(m *testing.M) {
	if dir := os.Getenv(crashDir); dir != "" {
		if err := runUntilCrash(dir, os.Getenv(crashBin), os.Getenv(crashAt)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// runUntilCrash returns nil if no job was left before the moment came.
func runUntilCrash(dir, bin, at string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, filepath.Join(dir, "dlish.db"), filepath.Join(dir, "media"))
	if err != nil {
		return err
	}
	q, err := New(ctx, Config{Store: db, Runner: ytdlp.Runner{ProxyURL: testProxy},
		Versions: &versions{bins: []updater.Binary{{Version: "2026.01.01", Path: bin}}}})
	if err != nil {
		return err
	}
	q.moveDisk = moveTestDisk(os.Getenv(moveWorld))
	q.updates.checked = time.Now()
	reached := map[string]int{} // one job, so one goroutine at a time
	q.crashAt = func(stage string) {
		reached[stage]++
		if fmt.Sprintf("%s %d", stage, reached[stage]) == at {
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
			select {}
		}
	}
	// Run only the move worker. Killing an unrelated library health check
	// mid-write would leave its own probe in the staging directory.
	if strings.HasPrefix(at, "move ") {
		work, err := db.NextMove(ctx)
		if err != nil {
			return err
		}
		return q.moveOne(ctx, work)
	}
	go func() {
		for ; ctx.Err() == nil; time.Sleep(20 * time.Millisecond) {
			if r, err := db.MoveReport(ctx); err == nil && r.Waiting > 0 {
				continue
			}
			if left, err := db.ListJobs(ctx, 1, model.JobQueued, model.JobRunning, model.JobWaiting, model.JobNeedsUser); err == nil && len(left) == 0 {
				cancel()
			}
		}
	}()
	if err := q.Run(ctx); err != nil {
		return err
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("neither crashed nor finished in time")
	}
	return nil
}

// crash reports whether the second process was killed, rather than done.
func (w *world) crash(at string) bool {
	w.t.Helper()
	cmd := exec.Command(os.Args[0])
	bin, _ := w.versions.Use()
	cmd.Env = append(os.Environ(), crashDir+"="+w.dir, crashBin+"="+bin.Path, crashAt+"="+at)
	output, err := cmd.CombinedOutput()
	if err == nil {
		return false
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		w.t.Fatalf("crashing at %q: %v\n%s", at, err, output)
	}
	return true
}

func TestKilledAtEveryStage(t *testing.T) {
	t.Parallel()
	// recovers reports whether the moment came at all.
	recovers := func(t *testing.T, at string, downloads int) bool {
		w := newWorld(t)
		item := w.add(w.fake.Video("example.test", "one", nil))
		if !w.crash(at) {
			return false
		}
		if job := w.job(item); job.State != model.JobRunning {
			t.Fatalf("a killed process left the job %s", job.State)
		}
		w.start()
		w.untilJob(item, model.JobDone)
		w.must(w.stop())
		w.wantFiled(item)
		if got := w.fake.Count("download"); got != downloads {
			t.Errorf("downloaded %d times, want %d", got, downloads)
		}
		return true
	}
	for at, downloads := range map[string]int{"downloading 1": 2, "downloading 4": 2, "downloaded 1": 2, "filed 1": 1} {
		t.Run(at, func(t *testing.T) {
			t.Parallel()
			if !recovers(t, at, downloads) {
				t.Error("this stage was never reached")
			}
		})
	}
	t.Run("filing", func(t *testing.T) {
		t.Parallel()
		steps := 0
		for recovers(t, fmt.Sprintf("journal %d", steps+1), 1) {
			steps++
		}
		if steps < 3 {
			t.Errorf("filing saved only %d steps", steps)
		}
	})
}
