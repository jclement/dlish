package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func copySetup(t *testing.T) (*world, store.MoveWork, MoveVideo) {
	return copyLayout(t, model.LayoutPlain)
}
func copyLayout(t *testing.T, layout model.Layout) (*world, store.MoveWork, MoveVideo) {
	w := newWorld(t)
	w.oldMoveFiles()
	w.library.Layout = layout
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	ctx := t.Context()
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	target := w.library
	target.ID = 0
	target.Name = "Elsewhere"
	target.Path = filepath.Join(w.dir, target.Name)
	w.must(filing.InitLibrary(target.Path))
	target, err := w.store.CreateLibrary(ctx, target)
	w.must(err)
	scope := MoveScope{Items: []int64{item.ID}, Target: target.ID}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	return w, next, plan.Videos[0]
}

func TestRefileRecoveryReplacement(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	original, e := os.ReadFile(v.From)
	w.must(e)
	w.queue.crashAt = func(stage string) {
		if stage == "move recorded" {
			i, e := os.Stat(v.To)
			w.must(e)
			w.must(os.WriteFile(v.To, bytes.Repeat([]byte{42}, len(original)), 0644))
			stamp := i.ModTime().Add(time.Second)
			w.must(os.Chtimes(v.To, stamp, stamp))
		}
	}
	_ = w.queue.moveOne(ctx, n)
	after, e := os.ReadFile(v.To)
	w.must(e)
	_, err := os.Stat(v.From)
	r, e := w.store.MoveReport(ctx)
	w.must(e)
	if err != nil || bytes.Equal(original, after) || r.Moved != 0 || len(r.Problems) == 0 {
		t.Fatal(err, r)
	}
}

func TestRefileRecoveryOrphan(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	w.queue.crashAt = func(stage string) {
		if stage == "move recorded" {
			w.must(os.Remove(v.To))
		}
	}
	_ = w.queue.moveOne(ctx, n)
	_, e := os.Stat(v.From)
	w.must(e)
	lib, f, e := w.store.MediaFile(ctx, n.ID)
	w.must(e)
	_, e = os.Stat(filepath.Join(lib.Path, f.Path))
	r, _ := w.store.MoveReport(ctx)
	if !os.IsNotExist(e) || r.Moved != 0 || len(r.Problems) == 0 {
		t.Fatal(e, r)
	}
}

func TestRefileRecoveryPartial(t *testing.T) {
	w, n, _ := copySetup(t)
	ctx := t.Context()
	once := false
	w.queue.moveDisk.Stat = func(root *os.Root, name string) (os.FileInfo, error) {
		if !once && strings.HasPrefix(name, ".dlish/move-") {
			once = true
			w.must(root.WriteFile(name, []byte("x"), 0644))
		}
		return root.Lstat(name)
	}
	w.must(w.queue.moveOne(ctx, n))
	r, e := w.store.MoveReport(ctx)
	w.must(e)
	if !once || r.Moved != 1 {
		t.Fatal(r)
	}
}

func TestRefileRecoverySkipped(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	w.must(w.store.StopMove(ctx))
	w.must(os.Remove(v.From))
	i, e := w.store.GetItem(ctx, n.ID)
	w.must(e)
	w.queue.shelves.Lock()
	_, _ = w.queue.wantAgain(ctx, i, i.Media, i.Route, true)
	w.queue.shelves.Unlock()
	for range 100 {
		i, e = w.store.GetItem(ctx, n.ID)
		w.must(e)
		if i.State == model.ItemMissing {
			return
		}
		time.Sleep(time.Millisecond * 10)
	}
	t.Fatal(i.State)
}

func TestRefileRecoveryRollbackAlias(t *testing.T) { onMoveDisks(t, rollbackAlias) }
func rollbackAlias(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	if !w.crash("move filed 1") {
		t.Fatal("missed crash")
	}
	n, e := w.store.NextMove(ctx)
	w.must(e)
	orig := w.library.Path
	target := filepath.Join(w.dir, "Elsewhere")
	w.must(os.RemoveAll(orig))
	w.must(os.Symlink(target, orig))
	_, e = os.Stat(v.From)
	w.must(e)
	_, e = os.Stat(v.To)
	w.must(e)
	done, _ := w.queue.Playing(n.ID)
	defer done()
	_ = w.queue.moveOne(ctx, n)
	_, a := os.Stat(v.From)
	_, b := os.Stat(v.To)
	r, _ := w.store.MoveReport(ctx)
	if a != nil || b != nil || r.Moved != 0 || len(r.Problems) == 0 {
		t.Fatal(a, b, r)
	}
}

func TestRefileRecoveryLocalRewind(t *testing.T) {
	w, n, _ := copySetup(t)
	ctx := t.Context()
	w.must(w.store.StopMove(ctx))
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{n.ID}}
	p, e := w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	v := p.Videos[0]
	if !w.crash("move recorded 1") {
		t.Fatal("no crash")
	}
	w.must(os.Rename(v.To, v.From))
	n, e = w.store.NextMove(ctx)
	w.must(e)
	_ = w.queue.moveOne(ctx, n)
	lib, f, e := w.store.MediaFile(ctx, n.ID)
	w.must(e)
	_, e = os.Stat(filepath.Join(lib.Path, f.Path))
	r, _ := w.store.MoveReport(ctx)
	if e != nil && (r.Moved != 0 || len(r.Problems) == 0) {
		t.Fatal(e, r)
	}
}

func TestRefileRecoveryUndoForeign(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	if !w.crash("move filed 1") {
		t.Fatal("missed crash")
	}
	n, e := w.store.NextMove(ctx)
	w.must(e)
	i, e := os.Stat(v.To)
	w.must(e)
	w.must(os.Remove(v.To))
	w.must(os.WriteFile(v.To, bytes.Repeat([]byte{42}, int(i.Size())), 0644))
	stamp := i.ModTime().Add(time.Second)
	w.must(os.Chtimes(v.To, stamp, stamp))
	done, _ := w.queue.Playing(n.ID)
	defer done()
	_ = w.queue.moveOne(ctx, n)
	_, e = os.Stat(v.To)
	w.must(e)
}

func TestRefileRecoveryShowRetry(t *testing.T) {
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	ctx := t.Context()
	w.library.Template = "New {channel} [{channel_id}]/Season {year}/S{year}E{episode} {title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Library: w.library.ID}
	p, e := w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	n, e := w.store.NextMove(ctx)
	w.must(e)
	w.must(w.queue.moveOne(ctx, n))
	w.must(w.store.StopMove(ctx))
	scope = MoveScope{Subscriptions: []int64{show.ID}}
	p, e = w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	n, e = w.store.NextMove(ctx)
	w.must(e)
	w.must(w.queue.moveOne(ctx, n))
	p, e = w.queue.PlanMove(ctx, scope)
	w.must(e)
	item, e := w.store.GetItem(ctx, n.ID)
	w.must(e)
	folder, e := w.store.ShowFolder(ctx, store.ShowPlace{LibraryID: w.library.ID, SeriesKey: item.SeriesKey})
	w.must(e)
	if folder != "New "+showFolder {
		t.Fatal("reservation", folder)
	}
	if p.Stay != 2 || w.isThere(showFolder) || !w.isThere("New "+showFolder+"/poster.png") || !w.isThere("New "+showFolder+"/tvshow.nfo") {
		t.Fatal(p.Videos, p.Stay, w.tree())
	}
}

func TestRefileRecoverySync(t *testing.T) {
	for _, fault := range []error{syscall.EIO, syscall.ENOSPC} {
		t.Run(fault.Error(), func(t *testing.T) {
			w, n, v := copySetup(t)
			w.queue.moveDisk.SyncDir = func(*os.Root, string) error { return fault }
			_ = w.queue.moveOne(t.Context(), n)
			_, err := os.Stat(v.From)
			w.must(err)
			r, err := w.store.MoveReport(t.Context())
			w.must(err)
			if r.Moved != 0 || len(r.Problems) == 0 {
				t.Fatal(r)
			}
		})
	}
}

func TestRefileRecoveryBlocked(t *testing.T) {
	w, n, _ := copySetup(t)
	checked := false
	w.queue.crashAt = func(stage string) {
		if stage == "move copied" {
			checked = true
			if !w.queue.shelves.TryLock() {
				t.Fatal("copy holds shelves")
			}
			w.queue.shelves.Unlock()
		}
	}
	w.must(w.queue.moveOne(t.Context(), n))
	if !checked {
		t.Fatal("missed copy")
	}
}

func TestRefileRecoveryShowRules(t *testing.T) {
	for _, subscribe := range []bool{false, true} {
		w := showWorld(t)
		ctx := t.Context()
		show, _ := w.addShow(w.channel("a"), Pick{What: PickAll}, subscribe)
		w.start()
		w.untilHave(show, "a")
		w.must(w.stop())
		if subscribe {
			w.must(w.store.Unsubscribe(ctx, show.ID))
		}
		target := w.library
		target.ID = 0
		target.Name = "Elsewhere"
		target.Path = filepath.Join(w.dir, target.Name)
		w.must(filing.InitLibrary(target.Path))
		target, err := w.store.CreateLibrary(ctx, target)
		w.must(err)
		_, err = w.store.CreateRule(ctx, model.Rule{LibraryID: target.ID, Match: model.Match{Sites: []string{"youtube.com"}}})
		w.must(err)
		// These videos still belong to the saved show, even without an active subscription.
		plan, err := w.queue.PlanMove(ctx, MoveScope{Library: w.library.ID, Rules: true})
		w.must(err)
		if plan.Stay != 1 || len(plan.work) != 0 {
			t.Fatal(plan)
		}
	}
}

func TestRefileRecoveryNoExclusive(t *testing.T) {
	w, n, v := copySetup(t)
	w.queue.moveDisk.Rename = func(int, string, int, string) error { return syscall.ENOSYS }
	w.queue.moveDisk.Link = func(*os.Root, string, string) error { return syscall.EOPNOTSUPP }
	w.queue.moveDisk.Copy = func(io.Writer, io.Reader) (int64, error) {
		t.Fatal("started copy before checking publication support")
		return 0, nil
	}
	w.must(w.queue.moveOne(t.Context(), n))
	if _, err := os.Stat(v.To); !os.IsNotExist(err) {
		t.Fatal("published without exclusive creation", err)
	}
	if _, err := os.Stat(v.From); err != nil {
		t.Fatal(err)
	}
	r, err := w.store.MoveReport(t.Context())
	w.must(err)
	if r.Moved != 0 || len(r.Problems) != 1 || !strings.Contains(r.Problems[0], "overwrite") {
		t.Fatal(r)
	}
}

// A stalled copy must not block a move between two other roots, or
// prevent a healthy library from taking the filing and deletion locks.
func TestRefileRecoveryIndependent(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.start()
	a := w.add(w.fake.Video("example.test", "first", nil))
	w.untilJob(a, model.JobDone)
	first := w.another(filepath.Join(w.dir, "healthy"), "")
	b := w.add(w.fake.Video("example.test", "second", nil))
	w.untilJob(b, model.JobDone)
	w.must(w.stop())
	target := first
	target.ID = 0
	target.Name = "Third"
	target.Path = filepath.Join(w.dir, "third")
	w.must(filing.InitLibrary(target.Path))
	target, err := w.store.CreateLibrary(ctx, target)
	w.must(err)
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	one, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{a.ID}, Target: target.ID})
	w.must(err)
	two, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{b.ID}})
	w.must(err)
	if len(one.work) != 1 || len(two.work) != 1 {
		t.Fatal(one.Videos, two.Videos)
	}
	w.must(w.store.BeginMove(ctx, append(one.work, two.work...)))
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.queue.moveDisk.Copy = func(out io.Writer, in io.Reader) (int64, error) {
		once.Do(func() { close(started); <-release })
		return io.Copy(out, in)
	}
	run, cancel := context.WithCancel(ctx)
	w.queue.workers.Go(func() { w.queue.keepMoving(run) })
	defer func() { cancel(); close(release); w.queue.workers.Wait() }()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("no copy")
	}
	w.until("healthy transfer", func() bool { r, err := w.store.MoveReport(ctx); return err == nil && r.Moved == 1 })
	if !w.queue.shelves.TryLock() {
		t.Fatal("held shelves on blocked disk")
	}
	w.queue.shelves.Unlock()
}

func TestRefileRecoveryParking(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	w.queue.moveDisk.Copy = func(out io.Writer, in io.Reader) (int64, error) {
		_, _ = io.CopyN(out, in, 1)
		w.must(os.Rename(marker, marker+".away"))
		return 1, syscall.ENOSPC
	}
	if err := w.queue.moveOne(ctx, n); !errors.Is(err, syscall.ENOSPC) {
		t.Fatal(err)
	}
	w.must(w.store.StopMove(ctx))
	w.must(w.store.ForgetMove(ctx))
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	if r.Deferred != 1 || r.Waiting != 0 || r.Moved != 0 {
		t.Fatal(r)
	}
	if _, err = w.queue.Delete(ctx, n.ID); err == nil {
		t.Fatal("deleted while parked")
	}
	w.must(w.store.MarkMissing(ctx, n.ID))
	item, err := w.store.GetItem(ctx, n.ID)
	w.must(err)
	if item.State != model.ItemHave {
		t.Fatal(item.State)
	}
	w.must(os.Rename(marker+".away", marker))
	w.open(w.dir)
	w.must(w.store.RetryMoves(ctx, true))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	if len(next.Journal) == 0 || len(next.Plan) == 0 {
		t.Fatal("lost paths")
	}
	w.must(w.queue.moveOne(ctx, next))
	if _, err = os.Stat(v.To); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(v.From); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestRefileRecoveryWriter(t *testing.T) {
	w, n, v := copySetup(t)
	var spec moveSpec
	w.must(json.Unmarshal(n.Plan, &spec))
	target := filepath.Join(spec.To.Path, spec.Transfers[0].To)
	once := false
	w.queue.crashAt = func(stage string) {
		if stage == "move journal" && !once {
			once = true
			w.must(os.WriteFile(target, []byte("another writer"), 0644))
		}
	}
	_ = w.queue.moveOne(t.Context(), n)
	data, err := os.ReadFile(target)
	w.must(err)
	if !once || string(data) != "another writer" {
		t.Fatal("overwrote writer")
	}
	_, err = os.Stat(v.From)
	w.must(err)
}

// Kill the real worker repeatedly during the same transfer. Check the actual
// bytes at durable names before allowing any recovery code to run.
func TestRefileRecoveryEachStep(t *testing.T) {
	onAllMoveDisks(t, crashCopy)
}

func crashCopy(t *testing.T) {
	w, work, _ := copySetup(t)
	ctx := t.Context()
	var spec moveSpec
	w.must(json.Unmarshal(work.Plan, &spec))
	originals := map[int][]byte{}
	for i, tr := range spec.Transfers {
		if tr.Source.Path != "" && tr.Content == nil {
			data, err := os.ReadFile(filepath.Join(spec.From.Path, tr.Source.Path))
			w.must(err)
			originals[i] = data
		}
	}
	if len(originals) == 0 {
		t.Fatal("missing originals")
	}
	steps := []string{"move written", "move copied", "move journal"}
	if os.Getenv(moveWorld) == "links" {
		steps = append(steps, "move linked")
	}
	for _, step := range append(steps, "move renamed", "move filed", "move recorded", "move retired", "move removed") {
		if !w.crash(step + " 1") {
			t.Fatal("missed", step)
		}
		row, err := w.store.MoveBySeq(ctx, work.Seq)
		w.must(err)
		var j struct{ Moves []filing.Move }
		w.must(json.Unmarshal(row.Journal, &j))
		w.must(json.Unmarshal(row.Plan, &spec))
		for i, want := range originals {
			names := []string{filepath.Join(spec.From.Path, spec.Transfers[i].Source.Path)}
			for _, m := range j.Moves {
				if m.Index == i {
					names = append(names, filepath.Join(spec.To.Path, m.From), filepath.Join(spec.To.Path, m.To), filepath.Join(spec.From.Path, m.Retire))
				}
			}
			found := false
			for _, name := range names {
				if got, e := os.ReadFile(name); e == nil && bytes.Equal(got, want) {
					found = true
					break
				}
			}
			if !found {
				t.Fatal(step, "lost", names)
			}
		}
	}
	row, err := w.store.MoveBySeq(ctx, work.Seq)
	w.must(err)
	w.must(w.queue.moveOne(ctx, row))
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	if r.Moved != 1 {
		t.Fatal(r)
	}
	released(t, w, work.ID)
	settledBatch(t, w)
	emptyStage(t, spec.From)
	emptyStage(t, spec.To)
}

// Older workers saved Undo before the first reverse rename failed on
// the share's write time. A retry must still publish the verified copy.
func TestRefileShareTimeRetry(t *testing.T) {
	for _, phase := range []string{"pending", "filed", "undo", "retry", "late", "sync"} {
		t.Run(phase, func(t *testing.T) {
			w, n, v := copySetup(t)
			ctx := t.Context()
			reset := func() {
				now := time.Now()
				w.must(os.Chtimes(v.To, now, now))
			}
			switch phase {
			case "sync":
				// Force the old read-only sync to test a correction at rename.
				w.queue.useMoveTestDisk("share")
				disk := &w.queue.moveDisk
				set := disk.Times
				disk.Times = func(root *os.Root, name string, a, b time.Time) error {
					w.must(set(root, name, a, b))
					f, err := root.Open(name)
					w.must(err)
					return errors.Join(disk.SyncFile(f), f.Close())
				}
			case "late":
				w.at("move filed", reset)
			default:
				stage := "move filed 1"
				if phase == "pending" {
					var p moveSpec
					w.must(json.Unmarshal(n.Plan, &p))
					stage = fmt.Sprintf("move renamed %d", len(p.Transfers))
				}
				if !w.crash(stage) {
					t.Fatal("missed", stage)
				}
				reset()
				if phase == "retry" {
					j := store.MoveJournal{Store: w.store, Seq: n.Seq}
					data, err := j.Load(ctx)
					w.must(err)
					var entry map[string]json.RawMessage
					w.must(json.Unmarshal(data, &entry))
					entry["undo"] = json.RawMessage("true")
					data, err = json.Marshal(entry)
					w.must(err)
					w.must(j.Save(ctx, data))
				}
				w.must(w.store.DeferMove(ctx, n.Seq, "changed during the move"))
				w.open(w.dir)
				if phase == "undo" {
					w.must(w.store.GiveUpMoves(ctx))
				} else {
					w.must(w.store.RetryMoves(ctx, true))
				}
				var err error
				n, err = w.store.NextMove(ctx)
				w.must(err)
			}
			at := w.queue.crashAt
			w.queue.crashAt = func(stage string) {
				at(stage)
				if stage == "move recorded" {
					row, err := w.store.MoveBySeq(ctx, n.Seq)
					w.must(err)
					var j struct{ Moves []filing.Move }
					w.must(json.Unmarshal(row.Journal, &j))
					info, err := os.Stat(v.To)
					w.must(err)
					if !j.Moves[len(j.Moves)-1].PlacedAt.Equal(info.ModTime()) {
						t.Fatal("journal kept the old time")
					}
				}
			}
			w.must(w.queue.moveOne(ctx, n))
			released(t, w, n.ID)
			want, gone := v.To, v.From
			if phase == "undo" {
				want, gone = gone, want
			}
			info, err := os.Stat(want)
			w.must(err)
			if phase == "sync" && time.Since(info.ModTime()) > time.Hour {
				t.Fatal("share did not restore the write time")
			}
			if _, err = os.Stat(gone); !os.IsNotExist(err) {
				t.Fatal("left copy", gone, err)
			}
			checkMovedTime(t, w, n.ID, want)
		})
	}
}

func TestRefileShareTimeThenLocal(t *testing.T) {
	t.Setenv(moveWorld, "share")
	w, n, v := copySetup(t)
	ctx := t.Context()
	w.must(w.queue.moveOne(ctx, n))
	lib, _, err := w.store.MediaFile(ctx, n.ID)
	w.must(err)
	lib.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, lib))
	scope := MoveScope{Items: []int64{n.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	w.must(w.queue.moveOne(ctx, next))
	released(t, w, n.ID)
	if _, err = os.Stat(v.To); !os.IsNotExist(err) {
		t.Fatal("old name remains", err)
	}
	checkMovedTime(t, w, n.ID, plan.Videos[0].To)
}

func TestRefileShareTimeAfterSwitch(t *testing.T) {
	for _, stage := range []string{"move recorded", "move retired", "move removed"} {
		t.Run(stage, func(t *testing.T) {
			w, n, v := copySetup(t)
			reset := false
			w.at(stage, func() {
				now := time.Now()
				w.must(os.Chtimes(v.To, now, now))
				if stage == "move recorded" {
					var p moveSpec
					w.must(json.Unmarshal(n.Plan, &p))
					for _, tr := range p.Transfers {
						w.must(os.Chtimes(filepath.Join(p.To.Path, tr.To), now, now))
					}
				}
				reset = true
			})
			w.must(w.queue.moveOne(t.Context(), n))
			if !reset {
				t.Fatal("missed", stage)
			}
			released(t, w, n.ID)
			checkMovedTime(t, w, n.ID, v.To)
		})
	}
}

func checkMovedTime(t *testing.T, w *world, id int64, name string) {
	t.Helper()
	ctx := t.Context()
	lib, media, err := w.store.MediaFile(ctx, id)
	w.must(err)
	if filepath.Join(lib.Path, media.Path) != name {
		t.Fatal("wrong video on record", media.Path)
	}
	files, err := w.store.ListFiles(ctx, id)
	w.must(err)
	for _, f := range files {
		info, err := os.Stat(filepath.Join(lib.Path, f.Path))
		w.must(err)
		if info.ModTime().UnixMilli() != f.ModifiedAt.UnixMilli() {
			t.Errorf("%s recorded %v, disk shows %v", f.Path, f.ModifiedAt, info.ModTime())
		}
	}
	_, err = w.queue.Delete(ctx, id)
	w.must(err)
	if _, err = os.Stat(name); !os.IsNotExist(err) {
		t.Fatal("delete left the video", err)
	}
}
