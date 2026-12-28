package queue

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func settledBatch(t *testing.T, w *world) {
	t.Helper()
	ctx := t.Context()
	w.must(w.store.GiveUpMoves(ctx))
	r, e := w.store.MoveReport(ctx)
	w.must(e)
	if r.Deferred != 0 || r.Waiting != 0 {
		t.Fatal("unfinished moves", r)
	}
	libs, e := w.store.ListLibraries(ctx)
	w.must(e)
	for _, lib := range libs {
		busy, e := w.store.LibraryBusy(ctx, lib.ID)
		w.must(e)
		if busy {
			t.Fatal("held library", lib.Name)
		}
	}
	w.must(w.queue.expire(ctx, true))
}

func released(t *testing.T, w *world, id int64) {
	t.Helper()
	pending, err := w.store.PendingRename(t.Context(), id)
	w.must(err)
	if pending {
		t.Fatal("video still locked", id)
	}
}

func TestRefileReleaseFull(t *testing.T) {
	w, n, v := copySetup(t)
	w.queue.moveDisk.Copy = func(out io.Writer, in io.Reader) (int64, error) {
		n, _ := io.CopyN(out, in, 1)
		return n, syscall.ENOSPC
	}
	_ = w.queue.moveOne(t.Context(), n)
	released(t, w, n.ID)
	var p moveSpec
	w.must(json.Unmarshal(n.Plan, &p))
	emptyStage(t, p.To)
	_, err := os.Stat(v.From)
	w.must(err)
	r, e := w.store.MoveReport(t.Context())
	w.must(e)
	if r.Moved != 0 || len(r.Problems) != 1 {
		t.Fatal(r)
	}
}

// A media server or a person touches one sidecar between the switch and the clean-up.
func TestRefileReleaseSidecar(t *testing.T) {
	for _, what := range []string{"rewritten nfo", "deleted picture"} {
		t.Run(what, func(t *testing.T) {
			w, n, v := copyLayout(t, model.LayoutVideo)
			ctx := t.Context()
			w.queue.crashAt = func(s string) {
				if s != "move recorded" {
					return
				}
				w.queue.crashAt = func(string) {}
				base := strings.TrimSuffix(v.To, filepath.Ext(v.To))
				if what == "rewritten nfo" {
					w.must(os.WriteFile(base+".nfo", []byte("<movie><title>by the media server</title></movie>"), 0644))
				} else {
					names, _ := filepath.Glob(filepath.Dir(v.To) + "/*")
					for _, f := range names {
						if x := filepath.Ext(f); x == ".jpg" || x == ".png" || x == ".webp" {
							w.must(os.Remove(f))
							t.Log("removed", f)
							break
						}
					}
				}
			}
			w.must(w.queue.moveOne(ctx, n))
			released(t, w, n.ID)
			_, err := os.Stat(v.To)
			w.must(err)
			if _, err = os.Stat(v.From); !os.IsNotExist(err) {
				t.Fatal("video not cleaned up", err)
			}
			r, e := w.store.MoveReport(ctx)
			w.must(e)
			if r.Moved != 1 || len(r.Problems) == 0 {
				t.Fatal(r)
			}
		})
	}
}

func TestRefileReleaseReuse(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	data, e := os.ReadFile(v.From)
	w.must(e)
	info, e := os.Stat(v.From)
	w.must(e)
	var p moveSpec
	w.must(json.Unmarshal(n.Plan, &p))
	if !w.crash("move removed " + fmt.Sprint(len(p.Files))) {
		t.Fatal("no crash")
	}
	w.must(os.MkdirAll(filepath.Dir(v.From), 0755))
	w.must(os.WriteFile(v.From, data, 0644))
	w.must(os.Chtimes(v.From, info.ModTime(), info.ModTime()))
	n, e = w.store.MoveBySeq(ctx, n.Seq)
	w.must(e)
	w.must(w.queue.moveOne(ctx, n))
	_, e = os.Stat(v.From)
	w.must(e)
	released(t, w, n.ID)
}

func TestRefileReleaseLinks(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	w.must(os.Link(v.From, filepath.Join(w.dir, "backup")))
	var p moveSpec
	w.must(json.Unmarshal(n.Plan, &p))
	plan, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{n.ID}, Target: p.To.ID})
	w.must(err)
	if len(plan.work) > 0 || !strings.Contains(plan.Videos[0].Why, "link") {
		t.Error(plan.Videos)
	}
	_ = w.queue.moveOne(ctx, n)
	released(t, w, n.ID)
	if _, err = os.Stat(v.To); !os.IsNotExist(err) {
		t.Fatal("published linked file")
	}
}

func TestRefileReleasePlayback(t *testing.T) {
	w, n, _ := copySetup(t)
	seen := 0
	w.queue.crashAt = func(step string) {
		if step == "move written" || step == "move retired" {
			end, ok := w.queue.Playing(n.ID)
			if !ok {
				t.Fatal("cannot play during", step)
			}
			end()
			seen++
		}
	}
	w.must(w.queue.moveOne(t.Context(), n))
	if seen < 2 {
		t.Fatal(seen)
	}
}

func showMove(t *testing.T) (*world, store.Show, MoveScope) {
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	w.library.Template = "New {channel} [{channel_id}]/Season {year}/S{year}E{episode} {title} [{id}]"
	w.must(w.store.UpdateLibrary(t.Context(), w.library))
	return w, show, MoveScope{Library: w.library.ID}
}

// One episode is being watched when its turn comes. Nothing else goes wrong.
func TestRefileReleaseShow(t *testing.T) {
	w, _, scope := showMove(t)
	ctx := t.Context()
	p, e := w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	first, e := w.store.NextMove(ctx)
	w.must(e)
	done, _ := w.queue.Playing(first.ID)
	w.must(w.queue.moveOne(ctx, first))
	done()
	last, e := w.store.NextMove(ctx)
	w.must(e)
	w.must(w.queue.moveOne(ctx, last))
	released(t, w, last.ID)
	p, e = w.queue.PlanMove(ctx, scope)
	w.must(e)
	if len(p.work) != 2 {
		t.Fatal(p.Videos)
	}
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	for range 2 {
		n, e := w.store.NextMove(ctx)
		w.must(e)
		w.must(w.queue.moveOne(ctx, n))
	}
	if w.isThere(showFolder) {
		t.Fatal(w.tree())
	}
}

// A new episode writes the show's NFO again while the old one is on its way.
func TestRefileReleaseUndoShared(t *testing.T) {
	w, _, scope := showMove(t)
	ctx := t.Context()
	p, e := w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, p.Token))
	first, e := w.store.NextMove(ctx)
	w.must(e)
	w.must(w.queue.moveOne(ctx, first))
	last, e := w.store.NextMove(ctx)
	w.must(e)
	w.queue.crashAt = func(s string) {
		if s == "move filed" {
			w.queue.crashAt = func(string) {}
			w.must(os.MkdirAll(filepath.Join(w.library.Path, showFolder), 0755))
			w.must(os.WriteFile(filepath.Join(w.library.Path, showFolder, "tvshow.nfo"), []byte("<tvshow/>"), 0644))
			w.queue.mu.Lock()
			w.queue.viewers = map[int64]int{last.ID: 1}
			w.queue.mu.Unlock()
		}
	}
	w.must(w.queue.moveOne(ctx, last))
	released(t, w, last.ID)
	data, e := os.ReadFile(filepath.Join(w.library.Path, showFolder, "tvshow.nfo"))
	w.must(e)
	if string(data) != "<tvshow/>" {
		t.Fatal("replaced new sidecar")
	}
}

func TestRefileReleaseGhost(t *testing.T) {
	for _, what := range []string{"other nfo", "to films", "edited poster"} {
		t.Run(what, func(t *testing.T) {
			w, _, scope := showMove(t)
			ctx := t.Context()
			if what == "other nfo" {
				// What an older dlish, or a channel with an older name, would have written.
				name := filepath.Join(w.library.Path, showFolder, "tvshow.nfo")
				b, e := os.ReadFile(name)
				w.must(e)
				i, e := os.Stat(name)
				w.must(e)
				b = []byte(strings.Replace(string(b), "<title>", "<title>x", 1)[:len(b)])
				w.must(os.WriteFile(name, b, 0644))
				w.must(os.Chtimes(name, i.ModTime(), i.ModTime()))

			} else {
				if what == "edited poster" {
					w.must(os.WriteFile(filepath.Join(w.library.Path, showFolder, "poster.png"), []byte("edited externally"), 0644))
				}
				target := w.library
				target.ID, target.Name, target.Path, target.Layout = 0, "Films", filepath.Join(w.dir, "Films"), model.LayoutVideo
				target.Template = "{title} [{id}]/{title} [{id}]"
				w.must(filing.InitLibrary(target.Path))
				target, e := w.store.CreateLibrary(ctx, target)
				w.must(e)
				scope.Target = target.ID
			}
			p, e := w.queue.PlanMove(ctx, scope)
			w.must(e)
			details := fmt.Sprint(p.Videos)
			if !strings.Contains(details, "tvshow.nfo") || !strings.Contains(details, "poster.png") || what == "to films" && !strings.Contains(details, ".dlish") {
				t.Fatal(details)
			}
			w.must(w.queue.StartMove(ctx, scope, p.Token))
			for range 2 {
				n, e := w.store.NextMove(ctx)
				w.must(e)
				w.must(w.queue.moveOne(ctx, n))
				released(t, w, n.ID)
			}
			r, _ := w.store.MoveReport(ctx)
			if what == "edited poster" {
				if r.Moved != 2 || !strings.Contains(details, "Leave ") || !w.isThere(showFolder+"/poster.png") || w.isThere(showFolder+"/tvshow.nfo") {
					t.Fatal(r, details, w.tree())
				}
				return
			}
			if r.Moved != 2 || w.isThere(showFolder) {
				t.Fatal(r, w.tree())
			}
		})
	}
}

func filmMoves(t *testing.T) (*world, int64, func(string) bool, func()) {
	w := newWorld(t)
	w.oldMoveFiles()
	ctx := t.Context()
	w.library.Layout, w.library.Template = model.LayoutVideo, "Name/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	move := func(template string) bool {
		w.library.Template = template
		w.must(w.store.UpdateLibrary(ctx, w.library))
		s := MoveScope{Items: []int64{item.ID}}
		p, e := w.queue.PlanMove(ctx, s)
		w.must(e)

		if len(p.work) == 0 {
			return false
		}
		w.must(w.queue.StartMove(ctx, s, p.Token))
		n, e := w.store.NextMove(ctx)
		w.must(e)
		w.must(w.queue.moveOne(ctx, n))
		released(t, w, n.ID)

		return true
	}
	older := func() { // the NFO an earlier title or an earlier dlish would have written
		files, e := w.store.ListFiles(ctx, item.ID)
		w.must(e)
		for _, f := range files {
			if f.Kind == "nfo" {
				name := filepath.Join(w.library.Path, f.Path)
				b, _ := os.ReadFile(name)
				b[len(b)-3] = 'X'
				w.must(os.WriteFile(name, b, 0644))
				w.must(os.Chtimes(name, f.ModifiedAt, f.ModifiedAt))
			}
		}
	}
	return w, item.ID, move, older
}

func TestRefileReleaseCapitals(t *testing.T) {
	w, id, move, older := filmMoves(t)
	move("Name/video {title} [{id}]")
	older()
	move("Name/VIDEO {title} [{id}]")
	if !move("Name/Video {title} [{id}]") {
		t.Fatal("backup blocked next rename")
	}
	d, e := w.queue.Delete(t.Context(), id)
	w.must(e)
	if strings.Contains(strings.Join(w.tree(), " "), ".previous") {
		t.Fatal(d, w.tree())
	}
}

func TestRefileReleaseNFO(t *testing.T) {
	w, _, move, _ := filmMoves(t)
	ctx := t.Context()
	w.queue.crashAt = func(s string) {
		if s == "move recorded" {
			w.must(os.WriteFile(filepath.Join(w.library.Path, "New", "Video one [one].nfo"), []byte("<movie><title>media server</title></movie>"), 0644))
		}
	}
	move("New/{title} [{id}]")
	w.must(w.store.StopMove(ctx))
	r, _ := w.store.MoveReport(ctx)
	if r.Moved != 1 || r.Deferred != 0 {
		t.Fatal(r)
	}
}

func TestRefileReleaseSpace(t *testing.T) {
	w, n, v := copySetup(t)
	var p moveSpec
	w.must(json.Unmarshal(n.Plan, &p))
	ctx := t.Context()
	calls := 0
	w.queue.moveDisk.Space = func(string) (int64, int64, error) { calls++; return 0, 100, nil }
	plan, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{n.ID}, Target: p.To.ID})
	w.must(err)
	if len(plan.work) != 0 || !strings.Contains(plan.Videos[0].Why, "space") {
		t.Fatal(plan.Videos)
	}
	calls = 0
	w.queue.moveDisk.Space = func(string) (int64, int64, error) {
		calls++
		if calls == 1 {
			return 1 << 40, 1 << 40, nil
		}
		return 0, 100, nil
	}
	w.must(w.queue.moveOne(ctx, n))
	if calls != 2 {
		t.Fatal("missing per-copy check", calls)
	}
	released(t, w, n.ID)
	emptyStage(t, p.To)
	_, err = os.Stat(v.From)
	w.must(err)
}

func TestRefileReleaseGiveUp(t *testing.T) {
	onAllMoveDisks(t, testRefileReleaseGiveUp)
}

func testRefileReleaseGiveUp(t *testing.T) {
	for _, stage := range []string{"move written", "move filed", "move recorded", "move retired"} {
		for _, side := range []string{"old", "new"} {
			t.Run(stage+"/"+side, func(t *testing.T) {
				w, n, v := copySetup(t)
				ctx := t.Context()
				var p moveSpec
				w.must(json.Unmarshal(n.Plan, &p))
				if !w.crash(stage + " 1") {
					t.Fatal("missed", stage)
				}
				n, e := w.store.MoveBySeq(ctx, n.Seq)
				w.must(e)
				var j struct{ Moves []filing.Move }
				w.must(json.Unmarshal(n.Journal, &j))
				first := j.Moves[0]
				copyName := v.To
				if stage == "move written" {
					copyName = filepath.Join(p.To.Path, first.From)
				}
				original, e := os.ReadFile(v.From)
				w.must(e)
				copied, e := os.ReadFile(copyName)
				w.must(e)
				root := p.From.Path
				if side == "new" {
					root = p.To.Path
				}
				w.must(os.Rename(root, root+".away"))
				if e = w.queue.moveOne(ctx, n); e == nil {
					t.Fatal("expected disk away")
				}
				r, e := w.store.MoveReport(ctx)
				w.must(e)
				if r.Deferred != 1 {
					t.Fatal(r)
				}
				w.must(w.store.GiveUpMoves(ctx))
				w.open(w.dir)
				if !n.Recorded {
					work, e := w.store.NextMove(ctx)
					w.must(e)
					if !work.GiveUp {
						t.Fatal("lost request")
					}
					w.must(w.queue.moveOne(ctx, work))
				}
				released(t, w, n.ID)
				settledBatch(t, w)
				r, e = w.store.MoveReport(ctx)
				w.must(e)
				msg := strings.Join(r.Problems, " ")
				record := v.From
				if n.Recorded {
					record = v.To
				}
				if strings.Contains(msg, "Move paused") || !strings.Contains(msg, "Video on record\n"+record) || !strings.Contains(msg, "will not clean up") {
					t.Fatal(msg)
				}
				if !strings.Contains(msg, "Check that the video on record plays before deleting any of these.") {
					t.Fatal(msg)
				}
				if !n.Recorded && (!strings.Contains(msg, copyName) || !strings.Contains(msg, "partial")) {
					t.Fatal(msg)
				}
				if strings.Contains(msg, first.Retire) != (stage == "move retired") || strings.Contains(msg, filepath.Join(p.To.Path, first.From)) != (stage == "move written") || strings.Contains(msg, v.To) == (stage == "move written") {
					t.Fatal(msg)
				}
				// Bring the disks back under different names. Giving up must not
				// have removed the partial file, the published copy or the original.
				for _, lib := range []model.Library{p.From, p.To} {
					old := lib.Path
					if old == root {
						old += ".away"
					}
					lib.Path += ".back"
					w.must(os.Rename(old, lib.Path))
					w.must(w.store.UpdateLibrary(ctx, lib))
				}
				for name, want := range map[string][]byte{v.From: original, copyName: copied} {
					name = strings.Replace(strings.Replace(name, p.From.Path, p.From.Path+".back", 1), p.To.Path, p.To.Path+".back", 1)
					got, e := os.ReadFile(name)
					w.must(e)
					if string(got) != string(want) {
						t.Fatal("changed", name)
					}
				}
				_, e = w.queue.Delete(ctx, n.ID)
				w.must(e)
				w.must(w.store.DeleteLibrary(ctx, p.From.ID))
				w.must(w.store.DeleteLibrary(ctx, p.To.ID))
			})
		}
	}
}

func TestRefileReleaseBrokenSource(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	if !w.crash("move filed 1") {
		t.Fatal("missed publication")
	}
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	w.must(os.Rename(marker, marker+".away"))
	w.must(os.Mkdir(marker, 0755))
	work, err := w.store.MoveBySeq(ctx, n.Seq)
	w.must(err)
	work.GiveUp = true
	w.must(w.queue.moveOne(ctx, work))
	released(t, w, n.ID)
	_, err = os.Stat(v.To)
	w.must(err)
}

func TestRefileReleaseEarlierNames(t *testing.T) {
	art := store.File{Path: "show/poster.jpg"}
	p := moveSpec{
		From:   model.Library{ID: 1, Path: "old"},
		To:     model.Library{ID: 2, Path: "new", Layout: model.LayoutPlain},
		Shared: []store.File{art},
		Transfers: []filing.Transfer{
			{Source: filing.File{Path: "show/one.nfo"}, Backup: ".dlish/one.nfo"},
			{To: "one.mp4"},
		},
	}
	msg := p.paths([]byte(`{"Moves":[{"Index":0}]}`), true)
	for _, name := range []string{"show/one.nfo", ".dlish/one.nfo", art.Path, filing.SavedPath(asFiled(art))} {
		if !strings.Contains(msg, filepath.Join(p.From.Path, name)) {
			t.Errorf("missing %s in %s", name, msg)
		}
	}
}

func TestRefileReleaseLocalUndo(t *testing.T) { onAllMoveDisks(t, testRefileReleaseLocalUndo) }

func testRefileReleaseLocalUndo(t *testing.T) {
	w, id, _, _ := filmMoves(t)
	ctx := t.Context()
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{id}}
	plan, e := w.queue.PlanMove(ctx, scope)
	w.must(e)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	if !w.crash("move filed 1") {
		t.Fatal("missed publication")
	}
	marker := filepath.Join(w.library.Path, filing.MarkerName)
	w.must(os.Rename(marker, marker+".away"))
	for range 2 {
		work, e := w.store.NextMove(ctx)
		w.must(e)
		if e = w.queue.moveOne(ctx, work); e == nil {
			t.Fatal("released local rename")
		}
		if work.GiveUp {
			r, e := w.store.MoveReport(ctx)
			w.must(e)
			msg := fmt.Sprint(r.Problems)
			if r.Deferred != 1 || strings.Contains(msg, "Move paused") || !strings.Contains(msg, filing.ErrNotMounted.Error()) {
				t.Fatal(r)
			}
		} else {
			w.must(w.store.GiveUpMoves(ctx))
		}
	}
	w.must(os.Rename(marker+".away", marker))
	w.must(w.store.RetryMoves(ctx, true))
	work, e := w.store.NextMove(ctx)
	w.must(e)
	w.must(w.queue.moveOne(ctx, work))
	released(t, w, id)
	_, e = os.Stat(plan.Videos[0].From)
	w.must(e)
}

func TestRefileReleasePlayingDuringCopy(t *testing.T) {
	w, n, v := copySetup(t)
	ctx := t.Context()
	var end func()
	w.queue.crashAt = func(stage string) {
		if stage == "move written" && end == nil {
			end, _ = w.queue.Playing(n.ID)
		}
	}
	w.must(w.queue.moveOne(ctx, n))
	if end == nil {
		t.Fatal("could not play")
	}
	end()
	r, e := w.store.MoveReport(ctx)
	w.must(e)
	msg := strings.Join(r.Problems, " ")
	if r.Moved != 0 || !strings.Contains(msg, "Nothing moved") || !strings.Contains(msg, "Preview again") {
		t.Fatal(r)
	}
	_, e = os.Stat(v.From)
	w.must(e)
	if _, e = os.Stat(v.To); !os.IsNotExist(e) {
		t.Fatal(e)
	}
}

func TestRefileReleaseReads(t *testing.T) {
	w, _, move, _ := filmMoves(t)
	reads := 0
	count := func(root *os.Root, name string) (*os.File, error) { reads++; return root.Open(name) }
	w.queue.moveDisk.Open = count
	if !move("New/{title} [{id}]") || reads != 0 {
		t.Fatal("local rename read files", reads)
	}
	w, n, _ := copySetup(t)
	w.queue.moveDisk.Open = count
	w.must(w.queue.moveOne(t.Context(), n))
	var p moveSpec
	w.must(json.Unmarshal(n.Plan, &p))
	if reads != 4*len(p.Transfers) {
		t.Fatal("expected one copy, one verification and one pair comparison per file", reads, len(p.Transfers))
	}
}

func TestRefileReleaseDuringUndo(t *testing.T) {
	w, id, move, _ := filmMoves(t)
	ctx := t.Context()
	w.queue.crashAt = func(stage string) {
		if stage != "move filed" {
			return
		}
		item, e := w.store.GetItem(ctx, id)
		w.must(e)
		item, e = w.queue.CheckStillThere(ctx, item)
		w.must(e)
		if item.State != model.ItemHave || w.queue.TakeOff(ctx, id) == nil {
			t.Fatal("unprotected while moving")
		}
		w.queue.mu.Lock()
		w.queue.viewers = map[int64]int{id: 1}
		w.queue.mu.Unlock()
	}
	if !move("New/{title} [{id}]") {
		t.Fatal("no move")
	}
	item, e := w.store.GetItem(ctx, id)
	w.must(e)
	if item.State != model.ItemHave {
		t.Fatal(item.State)
	}
	lib, file, e := w.store.MediaFile(ctx, id)
	w.must(e)
	_, e = os.Stat(filepath.Join(lib.Path, file.Path))
	w.must(e)
}

// A disk check that started without a pending row must finish before a
// move can start and undo, even if both would fit within the disk lookup.
func TestRefileReleaseCheckFence(t *testing.T) {
	w, n, _ := copySetup(t)
	q := w.queue
	ctx := t.Context()
	q.shelves.RLock()
	done := make(chan error, 1)
	go func() { done <- q.moveOne(ctx, n) }()
	// Wait until the worker has reached a write lock, either at the start
	// or (in the broken version) only after it has already moved the files.
	w.until("writer waiting", func() bool {
		if !q.shelves.TryRLock() {
			return true
		}
		q.shelves.RUnlock()
		return false
	})
	pending, err := w.store.PendingRename(ctx, n.ID)
	q.shelves.RUnlock()
	w.must(err)
	w.must(<-done)
	if pending {
		t.Fatal("started while a reader was examining the old name")
	}
}
