package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

type moveFixture struct {
	memoryJournal
	from, to model.Library
	plan     []Transfer
	fault    func() error
	recorded bool
}

func (f *moveFixture) Save(ctx context.Context, b []byte) error {
	if f.fault != nil {
		if err := f.fault(); err != nil {
			return err
		}
	}
	return f.memoryJournal.Save(ctx, b)
}

const wholeVideo = "a whole video"

func newMoveFixture(t *testing.T) *moveFixture {
	f := &moveFixture{from: model.Library{ID: 1, Path: t.TempDir()}, to: model.Library{ID: 2, Path: t.TempDir()}}
	must(t, InitLibrary(f.from.Path))
	must(t, InitLibrary(f.to.Path))
	name := filepath.Join(f.from.Path, "video.mkv")
	must(t, os.WriteFile(name, []byte(wholeVideo), fileMode))
	info, err := os.Stat(name)
	must(t, err)
	f.plan = []Transfer{{Source: File{Kind: FileMedia, Path: "video.mkv", Size: info.Size(), ModifiedAt: info.ModTime()}, To: "video.mkv"}}
	return f
}

func (f *moveFixture) run(ctx context.Context, d MoveFS, checkpoint func(string)) error {
	if !f.recorded {
		if _, err := d.Refile(ctx, f.from, f.to, f.plan, f, checkpoint); err != nil {
			return err
		}
		checkpoint("move filed")
		if _, err := d.VerifyTransfer(ctx, f.from, f.to, f.plan, f); err != nil {
			return err
		}
		f.recorded = true
		checkpoint("move recorded")
	}
	if err := d.FinishRefile(ctx, f.from, f.to, f.plan, f, true); err != nil {
		return err
	}
	if err := d.RemoveOriginal(ctx, f.from, f.to, f.plan[0], f, checkpoint); err != nil {
		return err
	}
	checkpoint("move removed")
	return d.FinishRefile(ctx, f.from, f.to, f.plan, f, true)
}

func (f *moveFixture) names(t *testing.T) []string {
	paths := []string{filepath.Join(f.from.Path, f.plan[0].Source.Path)}
	if f.entry != nil {
		var j journalEntry
		must(t, json.Unmarshal(f.entry, &j))
		m := j.Moves[0]
		paths = append(paths, filepath.Join(f.to.Path, m.From), filepath.Join(f.to.Path, m.To), filepath.Join(f.from.Path, m.Retire))
	}
	return paths
}

func (f *moveFixture) check(t *testing.T) {
	t.Helper()
	for _, p := range f.names(t) {
		if data, err := os.ReadFile(p); err == nil && string(data) == wholeVideo {
			return
		}
	}
	t.Fatal("no whole copy at", f.names(t))
}

// Fail one operation per run, walking the successful path until there is
// no next operation. Retry from only the durable journal and record phase.
func TestRefileRecoveryFaults(t *testing.T) {
	for _, fault := range []error{syscall.EIO, syscall.ENOSPC} {
		for _, phase := range []string{"move", "undo", "link"} {
			t.Run(fmt.Sprint(phase, "/", fault), func(t *testing.T) {
				ctx := t.Context()
				noop := func(string) {}
				for n := 1; ; n++ {
					f := newMoveFixture(t)
					if phase == "undo" {
						_, err := (MoveFS{}).Refile(ctx, f.from, f.to, f.plan, f, noop)
						must(t, err)
					}
					calls := 0
					hit := func() error {
						calls++
						if calls == n {
							return fault
						}
						return nil
					}
					f.fault = hit
					d := MoveFS{
						Stat: func(root *os.Root, name string) (os.FileInfo, error) {
							if e := hit(); e != nil {
								return nil, e
							}
							return root.Lstat(name)
						},
						Copy: func(w io.Writer, r io.Reader) (int64, error) {
							if e := hit(); e != nil {
								_, _ = io.CopyN(w, r, 1)
								return 1, e
							}
							return io.Copy(w, r)
						},
						SyncFile: func(*os.File) error { return hit() },
						Times: func(root *os.Root, name string, a, b time.Time) error {
							if e := hit(); e != nil {
								return e
							}
							return root.Chtimes(name, a, b)
						},
						Rename: func(a int, b string, c int, d string) error {
							if phase == "link" {
								return syscall.ENOSYS
							}
							if e := hit(); e != nil {
								return e
							}
							return exclusiveRename(a, b, c, d)
						},
						Link: func(root *os.Root, a, b string) error {
							if e := hit(); e != nil {
								return e
							}
							return root.Link(a, b)
						},
						SyncDir: func(*os.Root, string) error { return hit() },
						Remove: func(root *os.Root, name string) error {
							if e := hit(); e != nil {
								return e
							}
							return root.Remove(name)
						},
					}
					run := func(d MoveFS) error {
						if phase == "undo" {
							return d.FinishRefile(ctx, f.from, f.to, f.plan, f, false)
						}
						return f.run(ctx, d, noop)
					}
					err := run(d)
					f.check(t)
					if calls < n {
						must(t, err)
						break
					}
					if err == nil {
						t.Fatal("ignored fault", n)
					}
					f.fault = nil
					if e := run(MoveFS{}); e != nil {
						t.Fatal("retry", n, err, e)
					}
					f.check(t)
					names := f.names(t)
					want := 2
					if phase == "undo" {
						want = 0
					}
					for i, name := range names {
						data, e := os.ReadFile(name)
						if i == want && string(data) != wholeVideo || i != want && !errors.Is(e, os.ErrNotExist) {
							t.Fatal(n, name, e)
						}
					}
				}
			})
		}
	}
}

func TestRefileRecoveryEdits(t *testing.T) {
	for _, step := range []string{"move written", "move copied", "move journal", "move renamed", "move filed", "move recorded", "move retired", "move removed"} {
		t.Run(step, func(t *testing.T) {
			f := newMoveFixture(t)
			var edited string
			err := f.run(t.Context(), MoveFS{}, func(stage string) {
				if stage != step {
					return
				}
				names := f.names(t)
				edited = names[2]
				switch step {
				case "move written", "move copied", "move journal":
					edited = names[1]
				case "move retired":
					edited = names[3]
				}
				info, e := os.Stat(edited)
				must(t, e)
				must(t, os.WriteFile(edited, []byte("a wrong video"), fileMode))
				must(t, os.Chtimes(edited, info.ModTime(), info.ModTime()))
			})
			if err == nil || edited == "" {
				t.Fatal("accepted edit", step)
			}
			if step != "move removed" {
				f.check(t)
			}
			data, e := os.ReadFile(edited)
			must(t, e)
			if string(data) != "a wrong video" {
				t.Fatal("lost edit", step)
			}
		})
	}
}

func TestRefileRecoveryInterruptedWrite(t *testing.T) {
	for _, undo := range []bool{false, true} {
		f := newMoveFixture(t)
		ctx := t.Context()
		d := MoveFS{}
		_, err := d.Refile(ctx, f.from, f.to, f.plan, f, func(step string) {
			if step == "move written" {
				name := f.names(t)[0]
				stamp := f.plan[0].Source.ModifiedAt
				must(t, os.WriteFile(name, []byte("a wrong video"), fileMode))
				must(t, os.Chtimes(name, stamp, stamp))
			}
		})
		if err == nil {
			t.Fatal("accepted changed source")
		}
		if undo {
			err = d.FinishRefile(ctx, f.from, f.to, f.plan, f, false)
		} else {
			_, err = d.Refile(ctx, f.from, f.to, f.plan, f, func(string) {})
		}
		if err == nil {
			t.Fatal("discarded the last intact copy")
		}
		f.check(t)
	}
}

func TestRefileRecoveryUnsupported(t *testing.T) {
	for _, e := range []error{syscall.ENOSYS, syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP} {
		if !unsupported(fmt.Errorf("sync: %w", e)) || unsupported(errors.Join(e, syscall.EIO)) {
			t.Fatal(e)
		}
	}
}

// Leave exactly the private names a killed probe could have made. A nearby
// file is not evidence of ownership and must survive recovery.
func TestRefileReleaseProbes(t *testing.T) {
	f := newMoveFixture(t)
	ctx := t.Context()
	d := MoveFS{Copy: func(io.Writer, io.Reader) (int64, error) { return 0, syscall.EIO }}
	if _, err := d.Refile(ctx, f.from, f.to, f.plan, f, func(string) {}); !errors.Is(err, syscall.EIO) {
		t.Fatal(err)
	}
	var j journalEntry
	must(t, json.Unmarshal(f.entry, &j))
	for _, lib := range []model.Library{f.from, f.to} {
		for _, suffix := range []string{"-probe", "-probe-new", "-probe-neighbor"} {
			must(t, os.WriteFile(filepath.Join(lib.Path, j.Staging+suffix), nil, fileMode))
		}
	}
	must(t, os.Mkdir(filepath.Join(f.from.Path, j.Moves[0].Retire+"-parent"), folderMode))
	must(t, f.run(ctx, MoveFS{}, func(string) {}))
	for _, lib := range []model.Library{f.from, f.to} {
		entries, err := os.ReadDir(filepath.Join(lib.Path, stagingRoot))
		must(t, err)
		if len(entries) != 1 || entries[0].Name() != filepath.Base(j.Staging)+"-probe-neighbor" {
			t.Fatal(entries)
		}
	}
}

func TestRefileShareTimeProof(t *testing.T) {
	for _, which := range []string{"copy", "edited", "no digest", "original"} {
		t.Run(which, func(t *testing.T) {
			f := newMoveFixture(t)
			ctx := t.Context()
			d := MoveFS{}
			_, err := d.Refile(ctx, f.from, f.to, f.plan, f, func(string) {})
			must(t, err)
			name := f.names(t)[2]
			switch which {
			case "edited":
				must(t, os.WriteFile(name, []byte("a wrong video"), fileMode))
			case "no digest":
				var j journalEntry
				must(t, json.Unmarshal(f.entry, &j))
				j.Moves[0].Digest = ""
				f.entry, err = json.Marshal(j)
				must(t, err)
			case "original":
				name = f.names(t)[0]
			}
			stamp := time.Now().Add(-time.Hour)
			must(t, os.Chtimes(name, stamp, stamp))
			_, err = d.VerifyTransfer(ctx, f.from, f.to, f.plan, f)
			if (err == nil) != (which == "copy") {
				t.Fatal(which, err)
			}
			f.check(t)
		})
	}
}
