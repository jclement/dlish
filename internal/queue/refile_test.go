package queue

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"syscall"

	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
)

func TestRefile(t *testing.T) {
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	ctx := t.Context()
	scope := MoveScope{Items: []int64{item.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	if plan.Stay != 1 {
		t.Fatal(plan)
	}
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	plan, err = w.queue.PlanMove(ctx, scope)
	w.must(err)
	if len(plan.Videos) != 1 || plan.Videos[0].Why != "" {
		t.Fatal(plan)
	}
	before := plan.Videos[0]
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	w.until("moved", func() bool { r, e := w.store.MoveReport(ctx); return e == nil && r.Moved == 1 })
	if _, err := os.Stat(before.From); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if _, err := os.Stat(before.To); err != nil || filepath.Base(filepath.Dir(before.To)) != "New" {
		t.Fatal(before, err)
	}
}

func (w *world) oldMoveFiles() {
	now := time.Now()
	w.queue.crashAt = func(stage string) {
		if stage == "downloaded" {
			w.dateStaged(now.AddDate(-1, 0, 0), now.Add(-time.Hour))
		}
	}
}

func TestRefileCrash(t *testing.T) {
	onAllMoveDisks(t, testRefileCrash)
}
func testRefileCrash(t *testing.T) {
	stages := []string{"move journal", "move renamed", "move filed", "move recorded", "move removed"}
	if os.Getenv(moveWorld) == "links" {
		stages = append(stages, "move linked")
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			w := newWorld(t)
			w.oldMoveFiles()
			w.start()
			item := w.add(w.fake.Video("example.test", "one", nil))
			w.untilJob(item, model.JobDone)
			w.must(w.stop())
			ctx := t.Context()
			w.library.Template = "New/{title} [{id}]"
			w.must(w.store.UpdateLibrary(ctx, w.library))
			scope := MoveScope{Library: w.library.ID}
			plan, err := w.queue.PlanMove(ctx, scope)
			w.must(err)
			w.must(w.queue.StartMove(ctx, scope, plan.Token))
			if !w.crash(stage + " 1") {
				t.Fatal("did not crash")
			}
			checkJournalCopies(t, w, item.ID)
			w.open(w.dir)
			next, err := w.store.NextMove(ctx)
			w.must(err)
			w.must(w.queue.moveOne(ctx, next))
			r, err := w.store.MoveReport(ctx)
			w.must(err)
			emptyStage(t, w.library)
			released(t, w, item.ID)
			settledBatch(t, w)
			if r.Moved != 1 || len(r.Problems) != 0 {
				t.Fatal(r)
			}
			if _, err = os.Stat(plan.Videos[0].To); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRefileShow(t *testing.T) {
	w := showWorld(t)
	show, _ := w.addShow(w.channel("a", "b"), Pick{What: PickAll}, true)
	w.start()
	w.untilHave(show, "a", "b")
	w.must(w.stop())
	ctx := t.Context()
	w.library.Template = "New {channel} [{channel_id}]/Season {year}/S{year}E{episode} {title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Library: w.library.ID}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	var details []string
	for _, video := range plan.Videos {
		details = append(details, video.Files...)
	}
	for _, name := range []string{"poster.png", "tvshow.nfo"} {
		if !strings.Contains(strings.Join(details, " "), name) {
			t.Fatal(name, details)
		}
	}
	if len(plan.work) != 2 {
		t.Fatal(plan.Videos)
	}
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	for range 2 {
		next, err := w.store.NextMove(ctx)
		w.must(err)
		w.must(w.queue.moveOne(ctx, next))
	}
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	if w.isThere(showFolder) || r.Moved != 2 || len(r.Problems) > 0 || !w.isThere("New "+showFolder+"/poster.png") || !w.isThere("New "+showFolder+"/tvshow.nfo") {
		t.Fatal(r, w.tree())
	}
}

func TestRefileRefusals(t *testing.T) { onMoveDisks(t, testRefileRefusals) }
func testRefileRefusals(t *testing.T) {
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	ctx := t.Context()
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{item.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	refused := func() {
		t.Helper()
		now, err := w.queue.PlanMove(ctx, scope)
		w.must(err)
		if len(now.work) != 0 || len(now.Videos) != 1 || now.Videos[0].Why == "" {
			t.Fatal(now)
		}
		if err = w.queue.StartMove(ctx, scope, plan.Token); err != ErrNotAgreed {
			t.Fatal(err)
		}
	}
	done, ok := w.queue.Playing(item.ID)
	if !ok {
		t.Fatal("cannot play")
	}
	refused()
	done()
	to := plan.Videos[0].To
	w.must(os.MkdirAll(filepath.Dir(to), 0755))
	w.must(os.WriteFile(to, []byte("foreign"), 0644))
	refused()
	w.must(os.Remove(to))
	files, err := w.store.ListFiles(ctx, item.ID)
	w.must(err)
	for _, file := range files {
		if file.Kind != "media" {
			name := filepath.Join(w.library.Path, file.Path)
			w.must(os.WriteFile(name, []byte("edited"), 0644))
			refused()
			w.must(os.Remove(name))
			refused()
			return
		}
	}
	t.Fatal("no sidecar")
}

func TestRefileRounds(t *testing.T) {
	onAllMoveDisks(t, testRefileRounds)
}
func testRefileRounds(t *testing.T) {
	w := newWorld(t)
	w.oldMoveFiles()
	ctx := t.Context()
	libs := []model.Library{w.library}
	for _, name := range []string{"East", "West"} {
		lib := w.library
		lib.ID = 0
		lib.Name = name
		lib.Path = filepath.Join(w.dir, name)
		w.must(filing.InitLibrary(lib.Path))
		lib, err := w.store.CreateLibrary(ctx, lib)
		w.must(err)
		libs = append(libs, lib)
	}
	w.start()
	var ids []int64
	home := map[int64]int64{}
	for _, name := range []string{"one", "two", "three"} {
		item := w.add(w.fake.Video("example.test", name, nil))
		w.untilJob(item, model.JobDone)
		ids = append(ids, item.ID)
		home[item.ID] = w.library.ID
		_, err := w.store.SaveProgress(ctx, item.ID, time.Minute, time.Hour)
		w.must(err)
	}
	w.must(w.stop())
	random := rand.New(rand.NewPCG(77, 31))
	for range 24 {
		id := ids[random.IntN(len(ids))]
		target := libs[random.IntN(len(libs))]
		scope := MoveScope{Items: []int64{id}, Target: target.ID}
		plan, err := w.queue.PlanMove(ctx, scope)
		w.must(err)
		if target.ID == home[id] {
			if plan.Stay != 1 {
				t.Fatal(plan)
			}
			continue
		}
		w.must(w.queue.StartMove(ctx, scope, plan.Token))
		if random.IntN(4) == 0 {
			w.must(w.store.StopMove(ctx))
		} else {
			next, err := w.store.NextMove(ctx)
			w.must(err)
			w.must(w.queue.moveOne(ctx, next))
			home[id] = target.ID
		}
		settledBatch(t, w)
		for _, l := range libs {
			emptyStage(t, l)
		}
		for _, one := range ids {
			released(t, w, one)
			card, err := w.store.GetPlayable(ctx, one)
			w.must(err)
			if card.Card.Position != time.Minute || card.Card.LibraryID != home[one] {
				t.Fatal(card.Card, home)
			}
			files, err := w.store.ListFiles(ctx, one)
			w.must(err)
			if len(files) == 0 {
				t.Fatal("lost file records")
			}
			for _, file := range files {
				for _, l := range libs {
					info, err := os.Stat(filepath.Join(l.Path, file.Path))
					if (err == nil) != (l.ID == file.LibraryID) {
						t.Fatal(l, file, err)
					}
					if err == nil && (info.ModTime().UnixMilli() != file.ModifiedAt.UnixMilli() || time.Since(info.ModTime()) < time.Hour) {
						t.Fatal("lost the original timestamp", info.ModTime(), file)
					}
				}
			}
		}
	}
}

func TestRefileDeletionWins(t *testing.T) { onMoveDisks(t, testRefileDeletionWins) }
func testRefileDeletionWins(t *testing.T) {
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	ctx := t.Context()
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{item.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	selection := store.Scope{Items: scope.Items}
	agreed := yesTo(w.plan(selection))
	w.queue.crashAt = func(step string) {
		if step == "move filed" {
			w.must(w.queue.StartDeletion(ctx, selection, agreed))
		}
	}
	w.must(w.queue.moveOne(ctx, next))
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	emptyStage(t, w.library)
	if r.Moved != 0 || len(r.Problems) != 1 {
		t.Fatal(r)
	}
	if _, err = os.Stat(plan.Videos[0].To); !os.IsNotExist(err) {
		t.Fatal("left a duplicate", err)
	}
	if _, err = os.Stat(plan.Videos[0].From); err != nil {
		t.Fatal(err)
	}
}

func TestRefileLinkedRootsAndAway(t *testing.T) { onMoveDisks(t, testRefileLinkedRootsAndAway) }
func testRefileLinkedRootsAndAway(t *testing.T) {
	w := newWorld(t)
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	ctx := t.Context()
	alias := w.library.Path + "-alias"
	w.must(os.Symlink(w.library.Path, alias))
	old := w.another(alias, "")
	scope := MoveScope{Items: []int64{item.ID}, Target: w.library.ID}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	if len(plan.work) > 0 || plan.Videos[0].Why == "" {
		t.Fatal("accepted alias", plan)
	}
	w.library.Template = "Moved/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	plan, err = w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	work, err := w.store.NextMove(ctx)
	w.must(err)
	marker := filepath.Join(old.Path, filing.MarkerName)
	w.must(os.Rename(marker, marker+".away"))
	w.must(w.queue.moveOne(ctx, work))
	released(t, w, work.ID)
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	if len(r.Problems) != 1 || r.Deferred != 0 || r.Moved != 0 {
		t.Fatal(r)
	}
	if _, err = os.Stat(plan.Videos[0].To); !os.IsNotExist(err) {
		t.Fatal("file appeared on an absent disk")
	}
	w.must(os.Rename(marker+".away", marker))
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	work, err = w.store.NextMove(ctx)
	w.must(err)
	w.must(w.queue.moveOne(ctx, work))
	if _, err = os.Stat(plan.Videos[0].To); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(plan.Videos[0].From); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func TestRefileLeavesAnExistingFolder(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.library.Template = "Someone else/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	folder := filepath.Join(w.library.Path, "Someone else")
	w.must(os.Mkdir(folder, 0755))
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	w.library.Template = ""
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{item.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	w.must(w.queue.moveOne(ctx, next))
	entries, err := os.ReadDir(folder)
	w.must(err)
	if len(entries) != 0 {
		t.Fatal(entries)
	}
}

func TestRefileAcrossLibrariesCrashAtEachRename(t *testing.T) {
	onMoveDisks(t, testRefileAcrossLibrariesCrashAtEachRename)
}
func testRefileAcrossLibrariesCrashAtEachRename(t *testing.T) {
	w := newWorld(t)
	w.oldMoveFiles()
	ctx := t.Context()
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	target := w.library
	target.ID = 0
	target.Name = "Series"
	target.Path = filepath.Join(w.dir, "Series")
	target.Layout = model.LayoutShow
	w.must(filing.InitLibrary(target.Path))
	target, err := w.store.CreateLibrary(ctx, target)
	w.must(err)
	scope := MoveScope{Items: []int64{item.ID}, Target: target.ID}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	if len(plan.work) != 1 {
		t.Fatal(plan.Videos)
	}
	var spec moveSpec
	w.must(json.Unmarshal(plan.work[0].Plan, &spec))
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	if !w.crash("move copied 1") {
		t.Fatal("missed the staged copy")
	}
	for i := range spec.Transfers {
		if !w.crash("move renamed 1") {
			t.Fatal("never reached", i)
		}
		files, err := w.store.ListFiles(ctx, item.ID)
		w.must(err)
		for _, f := range files {
			if f.LibraryID != w.library.ID {
				t.Fatal("switched too early", f)
			}
			if _, err = os.Stat(filepath.Join(w.library.Path, f.Path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	next, err := w.store.NextMove(ctx)
	w.must(err)
	w.must(w.queue.moveOne(ctx, next))
	current, err := w.store.GetItem(ctx, item.ID)
	w.must(err)
	emptyStage(t, target)
	released(t, w, item.ID)
	settledBatch(t, w)
	if current.Episode == 0 || current.Route.LibraryID != target.ID {
		t.Fatal(current)
	}
	if _, err = os.Stat(filepath.Join(target.Path, spec.Folder, "tvshow.nfo")); err != nil {
		t.Fatal(err)
	}
}

// The crash subprocess inherits the same disk behaviour as its parent.
const moveWorld = "DLISH_TEST_MOVE_DISK"

func onAllMoveDisks(t *testing.T, test func(*testing.T)) {
	onMoveDisks(t, test)
	t.Run("links", func(t *testing.T) { t.Setenv(moveWorld, "links"); test(t) })
}

func onMoveDisks(t *testing.T, test func(*testing.T)) {
	for _, world := range []string{"disk", "share", "limited"} {
		t.Run(world, func(t *testing.T) {
			t.Setenv(moveWorld, world)
			test(t)
		})
	}
}

func (q *Queue) useMoveTestDisk(world string) {
	disk := &q.moveDisk
	if world == "links" {
		disk.Rename = func(int, string, int, string) error { return syscall.EOPNOTSUPP }
	}
	if world != "share" && world != "limited" {
		return
	}
	// A second file sync after setting an old time can make the share
	// restore the write time at the next rename, even on a read-only handle.
	type write struct {
		name   string
		stamp  time.Time
		synced bool
	}
	var writes sync.Map
	disk.Times = func(root *os.Root, name string, atime, mtime time.Time) error {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		writes.Store(info.Sys().(*syscall.Stat_t).Ino, write{name: name, stamp: info.ModTime()})
		return root.Chtimes(name, atime, mtime)
	}
	disk.SyncFile = func(file *os.File) error {
		info, err := file.Stat()
		if err != nil {
			return err
		}
		ino := info.Sys().(*syscall.Stat_t).Ino
		if value, ok := writes.Load(ino); ok {
			w := value.(write)
			w.synced = true
			writes.Store(ino, w)
		}
		return file.Sync()
	}
	disk.ShareClock = func(int) bool { return true }
	q.sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	disk.Stat = func(root *os.Root, name string) (os.FileInfo, error) {
		info, err := root.Lstat(name)
		if err == nil && info.Mode().IsRegular() {
			ino := info.Sys().(*syscall.Stat_t).Ino
			if value, ok := writes.Load(ino); ok && value.(write).name != name {
				w := value.(write)
				w.name = name
				writes.Store(ino, w)
				if !w.synced {
					return info, nil
				}
				if err = root.Chtimes(name, w.stamp, w.stamp); err != nil {
					return nil, err
				}
				return root.Lstat(name)
			}
		}
		if !errors.Is(err, os.ErrNotExist) {
			return info, err
		}
		dir, e := root.Open(filepath.Dir(name))
		if e != nil {
			return nil, err
		}
		names, e := dir.Readdirnames(-1)
		_ = dir.Close()
		if e != nil {
			return nil, e
		}
		for _, other := range names {
			if strings.EqualFold(other, filepath.Base(name)) {
				return root.Lstat(filepath.Join(filepath.Dir(name), other))
			}
		}
		return nil, err
	}
	if world == "limited" {
		disk.Link = func(*os.Root, string, string) error { return syscall.EOPNOTSUPP }
		disk.SyncDir = func(*os.Root, string) error { return syscall.EOPNOTSUPP }
	}
}

func emptyStage(t *testing.T, l model.Library) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(l.Path, ".dlish"))
	if err != nil && !os.IsNotExist(err) || len(entries) > 0 {
		t.Fatal("staging", entries, err)
	}
}

// Every original must be whole at a name in the database or journal,
// even when the old record still points to a name consumed by rename.
func checkJournalCopies(t *testing.T, w *world, id int64) {
	t.Helper()
	ctx := t.Context()
	work, err := w.store.NextMove(ctx)
	w.must(err)
	var journal struct{ Moves []filing.Move }
	w.must(json.Unmarshal(work.Journal, &journal))
	files, err := w.store.ListFiles(ctx, id)
	w.must(err)
	if len(files) == 0 {
		t.Fatal("missing file records")
	}
	for _, file := range files {
		names := []string{file.Path}
		for _, m := range journal.Moves {
			for _, name := range names {
				if m.From == name {
					names = append(names, m.To)
					break
				}
			}
		}
		whole := 0
		for _, name := range names {
			full := filepath.Join(w.library.Path, name)
			entries, err := os.ReadDir(filepath.Dir(full))
			if os.IsNotExist(err) {
				continue
			}
			w.must(err)
			for _, entry := range entries {
				if entry.Name() != filepath.Base(name) {
					continue
				}
				info, err := entry.Info()
				w.must(err)
				if info.Size() == file.Size && info.ModTime().Sub(file.ModifiedAt).Abs() <= 2*time.Second {
					whole++
				}
			}
		}
		if os.Getenv(moveWorld) == "links" && whole == 2 {
			a, e := os.Stat(filepath.Join(w.library.Path, names[0]))
			w.must(e)
			b, e := os.Stat(filepath.Join(w.library.Path, names[1]))
			w.must(e)
			if !os.SameFile(a, b) {
				t.Fatal("two independent copies after link")
			}
			continue
		}
		if whole != 1 {
			t.Fatalf("%d whole copies of %s at %v", whole, file.Path, names)
		}
	}
}

func TestRefileCaseCrash(t *testing.T) {
	onMoveDisks(t, func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		w.library.Template = "Old {title} [{id}]"
		w.must(w.store.UpdateLibrary(ctx, w.library))
		w.start()
		item := w.add(w.fake.Video("example.test", "one", nil))
		w.untilJob(item, model.JobDone)
		w.must(w.stop())
		w.library.Template = "OLD {title} [{id}]"
		w.must(w.store.UpdateLibrary(ctx, w.library))
		scope := MoveScope{Items: []int64{item.ID}}
		plan, err := w.queue.PlanMove(ctx, scope)
		w.must(err)
		if len(plan.work) != 1 {
			t.Fatal(plan.Videos)
		}
		w.must(w.queue.StartMove(ctx, scope, plan.Token))
		files, err := w.store.ListFiles(ctx, item.ID)
		w.must(err)
		for range 2 * len(files) {
			if !w.crash("move renamed 1") {
				t.Fatal("missed case rename")
			}
			checkJournalCopies(t, w, item.ID)
		}
		next, err := w.store.NextMove(ctx)
		w.must(err)
		w.must(w.queue.moveOne(ctx, next))
		emptyStage(t, w.library)
		released(t, w, item.ID)
		settledBatch(t, w)
		files, err = w.store.ListFiles(ctx, item.ID)
		w.must(err)
		for _, f := range files {
			if !strings.HasPrefix(f.Path, "OLD ") || !w.isThere(f.Path) {
				t.Fatal(f)
			}
		}
		check, err := w.queue.PlanMove(ctx, scope)
		w.must(err)
		if check.Stay != 1 {
			t.Fatal(check)
		}
	})
}

func TestRefileWanted(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	w.must(w.store.DeleteItem(ctx, item.ID))
	w.must(w.store.WantItem(ctx, item.ID, store.Route{LibraryID: w.library.ID}))
	for _, scope := range []MoveScope{{Library: w.library.ID}, {Items: []int64{item.ID}}} {
		plan, err := w.queue.PlanMove(ctx, scope)
		w.must(err)
		if len(plan.work) != 0 || len(plan.Videos) != 1 || !strings.Contains(plan.Videos[0].Why, "earlier download") {
			t.Fatal(plan)
		}
	}
	emptyStage(t, w.library)
}

func TestRefileSingleDelete(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	w.library.Template = "New/{title} [{id}]"
	w.must(w.store.UpdateLibrary(ctx, w.library))
	scope := MoveScope{Items: []int64{item.ID}}
	plan, err := w.queue.PlanMove(ctx, scope)
	w.must(err)
	w.must(w.queue.StartMove(ctx, scope, plan.Token))
	work, err := w.store.NextMove(ctx)
	w.must(err)
	done := make(chan error, 1)
	w.queue.crashAt = func(step string) {
		if step != "move filed" {
			return
		}
		go func() { _, err := w.queue.Delete(ctx, item.ID); done <- err }()
		w.until("deletion requested", func() bool { w.queue.mu.Lock(); defer w.queue.mu.Unlock(); return w.queue.deletingMoves[item.ID] > 0 })
	}
	w.must(w.queue.moveOne(ctx, work))
	w.must(<-done)
	r, err := w.store.MoveReport(ctx)
	w.must(err)
	if r.Moved != 0 || len(r.Problems) != 1 {
		t.Fatal(r)
	}
	for _, name := range []string{plan.Videos[0].From, plan.Videos[0].To} {
		if _, err := os.Stat(name); !os.IsNotExist(err) {
			t.Fatal(name, err)
		}
	}
	emptyStage(t, w.library)
}

func TestRefileDoesNotEraseLastCopy(t *testing.T) { onMoveDisks(t, testRefileDoesNotEraseLastCopy) }
func testRefileDoesNotEraseLastCopy(t *testing.T) {
	w := newWorld(t)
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
	if !w.crash("move filed 1") {
		t.Fatal("missed publication")
	}
	w.must(os.Remove(plan.Videos[0].From))
	next, err := w.store.NextMove(ctx)
	w.must(err)
	if err = w.queue.moveOne(ctx, next); err == nil {
		t.Fatal("lost the journal for the only copy")
	}
	if _, err = os.Stat(plan.Videos[0].To); err != nil {
		t.Fatal(err)
	}
}

func TestRefileAliasCleanup(t *testing.T) {
	onMoveDisks(t, func(t *testing.T) {
		w, n, v := copySetup(t)
		if !w.crash("move recorded 1") {
			t.Fatal("missed record")
		}
		ctx := t.Context()
		n, err := w.store.MoveBySeq(ctx, n.Seq)
		w.must(err)
		w.must(os.Rename(w.library.Path, w.library.Path+"-away"))
		w.must(os.Symlink(filepath.Join(w.dir, "Elsewhere"), w.library.Path))
		if err = w.queue.moveOne(ctx, n); err == nil {
			t.Fatal("removed alias")
		}
		for _, name := range []string{v.From, v.To} {
			if _, err = os.Stat(name); err != nil {
				t.Fatal(err)
			}
		}
	})
}

func TestRefileShareClock(t *testing.T) {
	onMoveDisks(t, func(t *testing.T) {
		w := newWorld(t)
		ctx := t.Context()
		w.start()
		item := w.add(w.fake.Video("example.test", "one", nil))
		w.untilJob(item, model.JobDone)
		w.must(w.stop())
		w.library.Template = "New/{title} [{id}]"
		w.must(w.store.UpdateLibrary(ctx, w.library))
		_, media, err := w.store.MediaFile(ctx, item.ID)
		w.must(err)
		info, err := os.Stat(filepath.Join(w.library.Path, media.Path))
		w.must(err)
		for _, drift := range []time.Duration{time.Second, 3 * time.Second} {
			stamp := info.ModTime().Add(drift)
			w.must(os.Chtimes(filepath.Join(w.library.Path, media.Path), stamp, stamp))
			plan, err := w.queue.PlanMove(ctx, MoveScope{Items: []int64{item.ID}})
			w.must(err)
			want := os.Getenv(moveWorld) != "disk" && drift == time.Second
			if (len(plan.work) == 1) != want {
				t.Fatal(drift, plan.Videos)
			}
		}
	})
}

// A second mount can hide that two paths name one directory entry. Only
// the copy published for this exact transfer is expected to match.
func TestRefilePossibleAlias(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.start()
	item := w.add(w.fake.Video("example.test", "one", nil))
	w.untilJob(item, model.JobDone)
	w.must(w.stop())
	lib, media, err := w.store.MediaFile(ctx, item.ID)
	w.must(err)
	actual := filepath.Join(lib.Path, media.Path)
	info, err := os.Stat(actual)
	w.must(err)
	source := media
	source.Path = filepath.Join("second", strings.ToUpper(filepath.Base(media.Path)))
	second := filepath.Join(lib.Path, source.Path)
	w.must(os.Mkdir(filepath.Dir(second), 0755))
	data, err := os.ReadFile(actual)
	w.must(err)
	w.must(os.WriteFile(second, data, 0644))
	w.must(os.Chtimes(second, info.ModTime(), info.ModTime()))
	w.queue.sameFile = func(os.FileInfo, os.FileInfo) bool { return false }
	if err = w.queue.unshared(ctx, lib, source, filing.Place{}); err == nil {
		t.Fatal("missed a possible alias")
	}
	w.must(w.queue.unshared(ctx, lib, source, filing.Place{Library: lib, Path: media.Path}))
}
