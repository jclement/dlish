package filing

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const jobID = 7

type memoryJournal struct {
	entry []byte
	err   error
}

func (j *memoryJournal) Load(context.Context) ([]byte, error) { return j.entry, nil }
func (j *memoryJournal) Save(_ context.Context, entry []byte) error {
	if j.err == nil {
		j.entry = slices.Clone(entry)
	}
	return j.err
}

// stage makes a library with one finished download in staging.
func stage(t *testing.T, req Request, files map[string]string) Request {
	t.Helper()
	if req.Library.Path == "" {
		req.Library.Path = filepath.Join(t.TempDir(), "library")
		if err := InitLibrary(req.Library.Path); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := PrepareStaging(req.Library, jobID, req.Media)
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range files {
		writeFile(t, filepath.Join(dir, name), content)
	}
	return req
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(name, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readTree returns every file in the library, keyed by path, without the marker.
func readTree(t *testing.T, library model.Library) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(library.Path, func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || entry.Name() == MarkerName {
			return err
		}
		content, err := os.ReadFile(name)
		relative, _ := filepath.Rel(library.Path, name)
		files[filepath.ToSlash(relative)] = string(content)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func download() map[string]string {
	return map[string]string{
		"media.mkv": "the video", "media.info.json": `{"id":"dQx3","extractor_key":"Youtube"}`,
		"media.jpg": "thumb", "media.en.srt": "subs", "poster.jpg": "poster",
	}
}

func TestApply(t *testing.T) {
	files := download()
	files["media.en.desktop"] = "[Desktop Entry]"
	req := stage(t, episode(), files)
	result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
	if err != nil {
		t.Fatal(err)
	}
	const base = "Copper Kettle [UCxxxx]/Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"
	tree := readTree(t, req.Library)
	for name, want := range map[string]string{base + ".mkv": "the video", base + ".jpg": "thumb", base + ".en.srt": "subs",
		"Copper Kettle [UCxxxx]/poster.jpg": "poster"} {
		if tree[name] != want {
			t.Errorf("%s = %q, want %q", name, tree[name], want)
		}
	}
	if len(tree) != 7 { // those four, info.json and two NFO files; staging is empty
		t.Errorf("tree = %q", slices.Sorted(maps.Keys(tree)))
	}
	last := result.Files[len(result.Files)-1]
	if last.Path != base+".mkv" || last.Kind != FileMedia || last.Size != 9 || result.ShowFolder != "Copper Kettle [UCxxxx]" {
		t.Errorf("result = %+v", result)
	}
	if !slices.Equal(result.Rejected, []string{"media.en.desktop"}) {
		t.Errorf("rejected = %q", result.Rejected)
	}
}

var errCrash = errors.New("crash")

type testDisk string

const (
	localDisk testDisk = "hard links"
	noLinks   testDisk = "no hard links"
	shareDisk testDisk = "different file numbers"
)

var testDisks = []testDisk{localDisk, noLinks, shareDisk}

// hiddenLink is the one file a share cannot prove belongs to the job after a crash.
// Look directly at the test disk to know which move, if any, was interrupted there.
func (disk testDisk) hiddenLink(t *testing.T, req Request, journal *memoryJournal) string {
	t.Helper()
	if disk != shareDisk || journal.entry == nil {
		return ""
	}
	var entry journalEntry
	must(t, json.Unmarshal(journal.entry, &entry))
	if entry.Step == len(entry.Moves) {
		return ""
	}
	move := entry.Moves[entry.Step]
	a, errA := os.Lstat(filepath.Join(req.Library.Path, entry.Staging, move.From))
	b, errB := os.Lstat(filepath.Join(req.Library.Path, move.To))
	if errA == nil && errB == nil && os.SameFile(a, b) {
		return move.To
	}
	return ""
}

// Crash at every checkpoint in turn, then resume, on filesystems with and without hard links. The
// files must match an uninterrupted run. Only a hidden link can change ownership, and the
// video must never be visible before its sidecars.
func TestResumeAfterACrashAtEveryStep(t *testing.T) {
	for _, disk := range testDisks {
		t.Run(string(disk), func(t *testing.T) {
			wantReq := stage(t, episode(), download())
			want, err := Apply(t.Context(), jobID, wantReq, &memoryJournal{})
			if err != nil {
				t.Fatal(err)
			}
			wantTree := readTree(t, wantReq.Library)

			crashes := 0
			for ; ; crashes++ {
				req, journal := stage(t, episode(), download()), &memoryJournal{}
				_, err := applyWithCrash(t, req, journal, disk, crashes)
				if err == nil {
					break // ran out of checkpoints
				}
				if !errors.Is(err, errCrash) {
					t.Fatalf("crash %d: %v", crashes, err)
				}
				checkVideoIsLast(t, req.Library, wantTree)
				// Crash again at the very next checkpoint, to cover recovery being interrupted.
				if _, err := applyWithCrash(t, req, journal, disk, 1); err != nil && !errors.Is(err, errCrash) {
					t.Fatalf("crash %d, second crash: %v", crashes, err)
				}
				checkVideoIsLast(t, req.Library, wantTree)
				hidden := disk.hiddenLink(t, req, journal)
				for i := range want.Files {
					want.Files[i].Found = want.Files[i].Path == hidden
				}
				got, err := applyWithCrash(t, req, journal, disk, -1)
				if err != nil {
					t.Fatalf("crash %d, resuming: %v", crashes, err)
				}
				if tree := readTree(t, req.Library); !reflect.DeepEqual(tree, wantTree) || !isSameResult(t, got, want) {
					t.Fatalf("crash %d: tree %q\nresult %+v", crashes, tree, got)
				}
			}
			// 7 files, each with at least: before and after the journal, placed, removed.
			if crashes < 28 {
				t.Errorf("only %d crash points were exercised", crashes)
			}
		})
	}
}

// applyWithCrash runs Apply and stops dead at the given checkpoint. Negative means never.
func applyWithCrash(t *testing.T, req Request, journal Journal, disk testDisk, at int) (Result, error) {
	t.Helper()
	f := disk.filer(t, req, journal, at)
	defer func() { _ = f.root.Close() }()
	return f.apply(t.Context(), jobID, req)
}

func (disk testDisk) undo(t *testing.T, req Request, journal Journal) error {
	t.Helper()
	f := disk.filer(t, req, journal, -1)
	defer func() { _ = f.root.Close() }()
	return f.undo(t.Context(), req.Library)
}

func (disk testDisk) filer(t *testing.T, req Request, journal Journal, at int) *filer {
	t.Helper()
	root, err := openLibrary(req.Library)
	if err != nil {
		t.Fatal(err)
	}
	filer := newFiler(root, journal)
	if disk == shareDisk {
		filer.sameFile = func(fs.FileInfo, fs.FileInfo) bool { return false }
	}
	if disk == noLinks {
		filer.link = func(string, string) error { return errors.ErrUnsupported }
	}
	filer.flush = func(string) error { return nil } // slow, and a simulated crash cannot tell
	filer.checkpoint = func(string) error {
		at--
		if at == -1 {
			return errCrash
		}
		return nil
	}
	return filer
}

func checkVideoIsLast(t *testing.T, library model.Library, want map[string]string) {
	t.Helper()
	tree := readTree(t, library)
	complete, video := true, false
	for name := range want {
		content, present := tree[name]
		if strings.HasSuffix(name, ".mkv") {
			video = present && content != ""
		} else if content != want[name] {
			complete = false
		}
	}
	if video && !complete {
		t.Fatalf("the video appeared before its sidecars: %q", slices.Sorted(maps.Keys(tree)))
	}
}

func TestNeverOverwrites(t *testing.T) {
	const base = "Copper Kettle/2026-12-26 - Descaling"
	video := episode()
	video.Library.Layout = model.LayoutVideo

	t.Run("another video adds the site", func(t *testing.T) {
		req := stage(t, video, download())
		theirs := filepath.Join(req.Library.Path, base+" [DQX3].mp4") // differs only in case and type
		writeFile(t, theirs, "theirs")
		result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
		if err != nil {
			t.Fatal(err)
		}
		tree := readTree(t, req.Library)
		if tree[base+" [DQX3].mp4"] != "theirs" || tree[base+" (youtube.com) [dQx3].mkv"] != "the video" {
			t.Errorf("tree = %q, result = %+v", tree, result)
		}
	})
	t.Run("the same video is reported", func(t *testing.T) {
		req := stage(t, video, download())
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
			t.Fatal(err)
		}
		before := readTree(t, req.Library)
		again := download()
		again["media.mkv"] = "a different encode"
		stage(t, req, again)
		var already *AlreadyFiledError
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); !errors.As(err, &already) || already.Path != base+" [dQx3].mkv" {
			t.Fatalf("err = %v", err)
		}
		if last := len(already.Files) - 1; last != 4 || timeless(t, already.Files)[last] != (File{Path: already.Path, Kind: FileMedia, Size: 9, Found: true}) {
			t.Errorf("files there = %+v", already.Files)
		}
		if after := readTree(t, req.Library); after[base+" [dQx3].mkv"] != before[base+" [dQx3].mkv"] {
			t.Error("the first copy changed")
		}
	})
	t.Run("a lost video returns beside its sidecars", func(t *testing.T) {
		req := stage(t, video, download())
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
			t.Fatal(err)
		}
		must(t, os.Remove(filepath.Join(req.Library.Path, base+" [dQx3].mkv")))
		writeFile(t, filepath.Join(req.Library.Path, base+" [dQx3].nfo"), "edited by hand")
		stage(t, req, download())
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
			t.Fatal(err)
		}
		tree := readTree(t, req.Library)
		if tree[base+" [dQx3].mkv"] != "the video" || tree[base+" [dQx3].nfo"] != "edited by hand" {
			t.Errorf("tree = %q", tree)
		}
	})
	t.Run("a file that appears midway", func(t *testing.T) {
		for _, disk := range testDisks {
			req, journal := stage(t, video, download()), &memoryJournal{}
			if _, err := applyWithCrash(t, req, journal, disk, 3); !errors.Is(err, errCrash) {
				t.Fatal(err)
			}
			theirs := filepath.Join(req.Library.Path, base+" [dQx3].mkv")
			writeFile(t, theirs, "theirs")
			if _, err := applyWithCrash(t, req, journal, disk, -1); !errors.Is(err, ErrCollision) {
				t.Fatalf("err = %v", err)
			}
			tree := readTree(t, req.Library)
			if tree[base+" [dQx3].mkv"] != "theirs" || tree[stagingDir(jobID, req.Media)+"/media.mkv"] != "the video" {
				t.Errorf("tree = %q", tree)
			}
		}
	})
	t.Run("shared show files stay as they are", func(t *testing.T) {
		req := stage(t, episode(), download())
		nfo := "Copper Kettle [UCxxxx]/tvshow.nfo"
		writeFile(t, filepath.Join(req.Library.Path, nfo), "mine")
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
			t.Fatal(err)
		}
		if got := readTree(t, req.Library)[nfo]; got != "mine" {
			t.Errorf("tvshow.nfo = %q", got)
		}
	})
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestExistingFolderSpellingIsKept(t *testing.T) {
	req := episode()
	req.Library.Layout = model.LayoutVideo
	req = stage(t, req, download())
	writeFile(t, filepath.Join(req.Library.Path, "COPPER kettle", "old.mkv"), "old")
	result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.Files[0].Path; !strings.HasPrefix(got, "COPPER kettle/") {
		t.Errorf("filed at %q", got)
	}
}

func TestSymlinksStayPut(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret")
	writeFile(t, secret, "secret")

	t.Run("never leave staging", func(t *testing.T) {
		req := stage(t, episode(), map[string]string{"media.mkv": "the video"})
		staging := filepath.Join(req.Library.Path, stagingDir(jobID, req.Media))
		must(t, os.Symlink(secret, filepath.Join(staging, "media.en.srt")))
		// Writing our NFO must not follow a link planted under its name either.
		must(t, os.Symlink("../../"+MarkerName, filepath.Join(staging, stagedItemNFO)))
		result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(result.Rejected, "media.en.srt") {
			t.Errorf("rejected = %q", result.Rejected)
		}
		for name, content := range readTree(t, req.Library) {
			if content == "secret" {
				t.Errorf("%s leaked", name)
			}
		}
		marker, err := os.ReadFile(filepath.Join(req.Library.Path, MarkerName))
		if err != nil || string(marker) != markerText {
			t.Errorf("marker = %q, %v", marker, err)
		}
	})
	t.Run("never lead out of the library", func(t *testing.T) {
		outside := t.TempDir()
		req := stage(t, episode(), download())
		must(t, os.Symlink(outside, filepath.Join(req.Library.Path, "Copper Kettle [UCxxxx]")))
		if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err == nil {
			t.Error("filed through a symlink that leaves the library")
		}
		if entries, _ := os.ReadDir(outside); len(entries) != 0 {
			t.Errorf("wrote %d entries outside", len(entries))
		}
	})
}

func TestUnmountedLibraryIsLeftAlone(t *testing.T) {
	req := stage(t, episode(), download())
	must(t, os.Remove(filepath.Join(req.Library.Path, MarkerName)))
	before := readTree(t, req.Library)
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); !errors.Is(err, ErrNotMounted) {
		t.Errorf("Apply: %v", err)
	}
	if _, err := PrepareStaging(req.Library, 8, req.Media); !errors.Is(err, ErrNotMounted) {
		t.Errorf("PrepareStaging: %v", err)
	}
	if err := DiscardStaging(req.Library, jobID, req.Media); !errors.Is(err, ErrNotMounted) {
		t.Errorf("DiscardStaging: %v", err)
	}
	if !reflect.DeepEqual(before, readTree(t, req.Library)) {
		t.Error("the library changed")
	}
}

// If the journal cannot be written the move must not happen: nothing would remember it.
func TestJournalFailureStopsBeforeAnyMove(t *testing.T) {
	req := stage(t, episode(), download())
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{err: errors.New("disk full")}); err == nil {
		t.Fatal("no error")
	}
	for name := range readTree(t, req.Library) {
		if !strings.HasPrefix(name, stagingRoot+"/") {
			t.Errorf("%s was filed", name)
		}
	}
}

func TestEmptyDownloadIsRefused(t *testing.T) {
	req := stage(t, episode(), map[string]string{"media.mkv": ""})
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("err = %v", err)
	}
}

// After a lost database job numbers repeat. A new job must not see an older one's files.
func TestStagingIsPerVideo(t *testing.T) {
	req := stage(t, episode(), download())
	other := episode()
	other.Library, other.Media.ID = req.Library, "other"
	stage(t, other, nil)
	if _, err := Apply(t.Context(), jobID, other, &memoryJournal{}); !errors.Is(err, ErrNoMedia) {
		t.Errorf("err = %v", err)
	}
}

func TestCheckLibrary(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "library")
	step := func() CheckStep {
		var failure *CheckError
		if err := CheckLibrary(dir); errors.As(err, &failure) {
			return failure.Step
		} else if err != nil {
			t.Fatal(err)
		}
		return ""
	}
	if got := step(); got != CheckOpen {
		t.Errorf("missing folder: %q", got)
	}
	must(t, os.Mkdir(dir, 0o755))
	if got := step(); got != CheckMarker {
		t.Errorf("no marker: %q", got)
	}
	must(t, InitLibrary(dir))
	must(t, InitLibrary(dir)) // safe to repeat
	if got := step(); got != "" {
		t.Errorf("good library: %q", got)
	}
	if entries, _ := os.ReadDir(filepath.Join(dir, stagingRoot)); len(entries) != 0 {
		t.Errorf("the check left %d files", len(entries))
	}
	if os.Geteuid() == 0 {
		t.Skip("root ignores folder permissions")
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	must(t, os.Chmod(dir, 0o555))
	if got := step(); got != CheckRename {
		t.Errorf("read-only root: %q", got)
	}
	must(t, os.Chmod(filepath.Join(dir, stagingRoot), 0o555))
	if got := step(); got != CheckCreate {
		t.Errorf("read-only staging: %q", got)
	}
	must(t, os.Chmod(filepath.Join(dir, stagingRoot), 0o755))
}

// Whenever filing stops, undoing it removes this job's own files and nothing else.
func TestUndoAfterACrashAtEveryStep(t *testing.T) {
	const show = "Copper Kettle [UCxxxx]/"
	for _, disk := range testDisks {
		finished, undone := 0, 0
		for at := 0; ; at++ {
			req, journal := stage(t, episode(), download()), &memoryJournal{}
			writeFile(t, filepath.Join(req.Library.Path, show+"Season 2026/notes.txt"), "mine")
			if _, err := applyWithCrash(t, req, journal, disk, at); err == nil {
				break
			}
			begun := journal.entry != nil
			err := disk.undo(t, req, journal)
			if errors.Is(err, ErrFiled) {
				finished++
				if _, err := applyWithCrash(t, req, journal, disk, -1); err != nil {
					t.Fatalf("crash %d could be neither undone nor finished: %v", at, err)
				}
				continue
			}
			if err != nil {
				t.Fatalf("crash %d: %v", at, err)
			}
			if !begun {
				continue
			}
			undone++
			tree := readTree(t, req.Library)
			if tree[show+"Season 2026/notes.txt"] != "mine" {
				t.Fatalf("crash %d: someone else's file is gone", at)
			}
			unsure := 0
			for name := range tree {
				switch {
				case strings.HasSuffix(name, ".mkv") && tree[name] != "", strings.HasPrefix(name, ".dlish/"):
					t.Errorf("crash %d: %s is still there", at, name)
				case strings.Contains(name, "[dQx3]"):
					unsure++ // the one step a crash can leave in doubt
				}
			}
			if unsure > 1 {
				t.Errorf("crash %d left %q", at, slices.Sorted(maps.Keys(tree)))
			}
		}
		if finished == 0 || undone < 20 {
			t.Errorf("finished %d and undid %d", finished, undone)
		}
	}
}

func TestUndoKeepsWhatItDidNotPlace(t *testing.T) {
	req, journal := episode(), &memoryJournal{}
	req.Library.Layout = model.LayoutVideo
	req = stage(t, req, download())
	const base = "Copper Kettle/2026-12-26 - Descaling [dQx3]"
	// Right after planning, someone puts the identical subtitle there, and a different video.
	if _, err := applyWithCrash(t, req, journal, localDisk, 2); !errors.Is(err, errCrash) {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(req.Library.Path, base+".en.srt"), "subs")
	writeFile(t, filepath.Join(req.Library.Path, base+".mkv"), "theirs")
	if _, err := Apply(t.Context(), jobID, req, journal); !errors.Is(err, ErrCollision) {
		t.Fatalf("err = %v", err)
	}
	must(t, Undo(t.Context(), req.Library, journal))
	want := map[string]string{base + ".en.srt": "subs", base + ".mkv": "theirs"}
	if tree := readTree(t, req.Library); !reflect.DeepEqual(tree, want) {
		t.Errorf("tree = %q, want %q", tree, want)
	}
	must(t, Undo(t.Context(), req.Library, &memoryJournal{}))
}

func TestCheckMounted(t *testing.T) {
	dir := t.TempDir()
	if err := CheckMounted(dir); !errors.Is(err, ErrNotMounted) {
		t.Errorf("without a marker: %v", err)
	}
	must(t, InitLibrary(dir))
	must(t, CheckMounted(dir))
}

// losePower imitates a disk that forgot every folder change of a filing while the journal, on another
// disk, kept its notes: whatever moved into the library is back in staging. claims leaves the marked
// file with which a move without hard links begins.
func losePower(t *testing.T, library model.Library, journal *memoryJournal, claims bool) {
	t.Helper()
	var entry journalEntry
	must(t, json.Unmarshal(journal.entry, &entry))
	for _, move := range entry.Moves {
		staged, placed := filepath.Join(library.Path, entry.Staging, move.From), filepath.Join(library.Path, move.To)
		if _, err := os.Lstat(staged); err == nil {
			must(t, os.RemoveAll(placed))
			continue
		}
		must(t, os.Rename(placed, staged))
		if claims {
			must(t, os.WriteFile(placed, []byte(move.Claim), 0o644))
		}
	}
}

func TestPowerCutAtEveryStep(t *testing.T) {
	want := stage(t, episode(), download())
	if _, err := Apply(t.Context(), jobID, want, &memoryJournal{}); err != nil {
		t.Fatal(err)
	}
	for _, disk := range testDisks {
		t.Run(string(disk), func(t *testing.T) {
			finished := false
			for at := 0; ; at++ {
				req, journal := stage(t, episode(), download()), &memoryJournal{}
				_, err := applyWithCrash(t, req, journal, disk, at)
				if err == nil {
					break
				}
				if journal.entry == nil {
					continue
				}
				var entry journalEntry
				must(t, json.Unmarshal(journal.entry, &entry))
				if _, err := os.Stat(filepath.Join(req.Library.Path, entry.Staging)); err != nil {
					continue // staging went last, after everything was seen in place
				}
				finished = finished || entry.Step == len(entry.Moves)
				losePower(t, req.Library, journal, disk == noLinks)
				if _, err := applyWithCrash(t, req, journal, disk, -1); err != nil {
					t.Fatalf("crash %d: %v", at, err)
				}
				if got, want := readTree(t, req.Library), readTree(t, want.Library); !reflect.DeepEqual(got, want) {
					t.Fatalf("crash %d: tree %q", at, slices.Sorted(maps.Keys(got)))
				}
			}
			if !finished {
				t.Error("never lost power after the last step")
			}
		})
	}
}

// finishedButNotCleaned runs a filing up to the point where only staging is left to delete.
func finishedButNotCleaned(t *testing.T) (Request, *memoryJournal, journalEntry) {
	t.Helper()
	var entry journalEntry
	for at := 0; ; at++ {
		req, journal := stage(t, episode(), download()), &memoryJournal{}
		if _, err := applyWithCrash(t, req, journal, localDisk, at); err == nil {
			t.Fatal("no such point")
		}
		if journal.entry == nil {
			continue
		}
		must(t, json.Unmarshal(journal.entry, &entry))
		if entry.Step == len(entry.Moves) {
			return req, journal, entry
		}
	}
}

func TestStagingStaysWhileAnythingIsMissing(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, video, staged string){
		"the video is nowhere": func(t *testing.T, video, _ string) { must(t, os.Remove(video)) },
		"the video is cut short": func(t *testing.T, video, staged string) {
			must(t, os.Rename(video, staged))
			must(t, os.WriteFile(video, []byte("the"), 0o644))
		},
		"the video is cut short and not in staging": func(t *testing.T, video, _ string) { must(t, os.WriteFile(video, []byte("the"), 0o644)) },
	} {
		t.Run(name, func(t *testing.T) {
			req, journal, entry := finishedButNotCleaned(t)
			staging, last := filepath.Join(req.Library.Path, entry.Staging), entry.Moves[len(entry.Moves)-1]
			writeFile(t, filepath.Join(staging, "evidence"), "x")
			damage(t, filepath.Join(req.Library.Path, last.To), filepath.Join(staging, last.From))
			if _, err := Apply(t.Context(), jobID, req, journal); err == nil {
				t.Error("it reported success")
			}
			if _, err := os.Stat(filepath.Join(staging, "evidence")); err != nil {
				t.Errorf("staging was deleted: %v", err)
			}
		})
	}
}

// Someone may edit or delete a sidecar in the moment before the job ends. That must neither fail the
// job for good nor delete staging.
func TestChangedSidecarDoesNotBlockTheJob(t *testing.T) {
	req, journal, entry := finishedButNotCleaned(t)
	must(t, os.Remove(filepath.Join(req.Library.Path, entry.Moves[0].To)))
	result, err := Apply(t.Context(), jobID, req, journal)
	if err != nil || len(result.Files) != len(entry.Moves)-1 {
		t.Errorf("%d files, %v", len(result.Files), err)
	}
	if _, err := os.Stat(filepath.Join(req.Library.Path, entry.Staging)); err != nil {
		t.Errorf("staging was deleted: %v", err)
	}
}

func TestUndoAfterAPowerCut(t *testing.T) {
	req, journal, _ := finishedButNotCleaned(t)
	losePower(t, req.Library, journal, false)
	if err := Undo(t.Context(), req.Library, journal); err != nil {
		t.Errorf("the video is not in the library, yet: %v", err)
	}
	req, journal, _ = finishedButNotCleaned(t)
	if err := Undo(t.Context(), req.Library, journal); !errors.Is(err, ErrFiled) {
		t.Errorf("the video is in the library, yet: %v", err)
	}
}

// Taking an empty file for the video would delete the download.
func TestEmptyFileIsNotTheVideo(t *testing.T) {
	req := episode()
	req.Library.Layout = model.LayoutVideo
	req = stage(t, req, download())
	const base = "Copper Kettle/2026-12-26 - Descaling [dQx3]"
	writeFile(t, filepath.Join(req.Library.Path, base+".mkv"), "")
	writeFile(t, filepath.Join(req.Library.Path, base+".info.json"), download()["media.info.json"])
	result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
	if err != nil {
		t.Fatal(err)
	}
	if got := readTree(t, req.Library)[result.Files[len(result.Files)-1].Path]; got != "the video" {
		t.Errorf("the library has %q", got)
	}
}

// yt-dlp gives plain links an ID that is only the last part of the address.
func TestPlainLinksWithOneName(t *testing.T) {
	info := func(host string) map[string]string {
		files := download()
		files["media.info.json"] = `{"id":"video","extractor_key":"Generic","webpage_url":"http://` + host + `/clips/video.mp4"}`
		files["media.mkv"] = "from " + host
		return files
	}
	req := episode()
	req.Library.Layout = model.LayoutPlain
	link := func(host string) {
		req.Media.Extractor, req.Media.URL = "generic", "http://"+host+"/clips/video.mp4"
		req.Media.ID = model.VideoID("generic", "video", req.Media.URL)
	}
	link("one.test")
	req = stage(t, req, info("one.test"))
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
		t.Fatal(err)
	}
	var already *AlreadyFiledError
	req = stage(t, req, info("one.test"))
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); !errors.As(err, &already) {
		t.Errorf("the same link again: %v", err)
	}
	must(t, DiscardStaging(req.Library, jobID, req.Media))
	link("two.test")
	req = stage(t, req, info("two.test"))
	if _, err := Apply(t.Context(), jobID, req, &memoryJournal{}); err != nil {
		t.Errorf("another site's video.mp4: %v", err)
	}
}

// A name in the library must be on the disk, with all folders above it, before the one in staging goes.
func TestDestinationIsFlushedFirst(t *testing.T) {
	for name, hardLinks := range map[string]bool{"hard links": true, "no hard links": false} {
		t.Run(name, func(t *testing.T) {
			req := stage(t, episode(), download())
			root, err := openLibrary(req.Library)
			must(t, err)
			defer func() { _ = root.Close() }()
			f, flushed, gone := newFiler(root, &memoryJournal{}), map[string]bool{}, 0
			if !hardLinks {
				f.link = func(string, string) error { return errors.ErrUnsupported }
			}
			f.flush = func(name string) error { flushed[name] = true; return f.sync(name) }
			f.checkpoint = func(point string) error {
				switch point {
				case "after journal":
					clear(flushed)
				case "unlinked", "renamed":
					gone++
					if !flushed["."] || !flushed["Copper Kettle [UCxxxx]"] || len(flushed) < 4 {
						t.Errorf("only %q was flushed", slices.Sorted(maps.Keys(flushed)))
					}
				}
				return nil
			}
			if _, err := f.apply(t.Context(), jobID, req); err != nil || gone != 7 {
				t.Errorf("%d files, %v", gone, err)
			}
		})
	}
}

// A power cut can bring a staged sidecar back after Jellyfin rewrote the one in the library. The job must
// then neither fail for ever nor touch the rewritten file. The video itself gets no such trust.
func TestRewrittenSidecarWithItsStagedCopy(t *testing.T) {
	for name, staged := range map[string]string{"staged copy as it was": "", "both rewritten": "rewritten by a person"} {
		t.Run(name, func(t *testing.T) {
			req, journal, entry := finishedButNotCleaned(t)
			at := slices.IndexFunc(entry.Moves, func(m Move) bool { return !m.KeepExisting && m.Kind != FileMedia })
			move := entry.Moves[at]
			library, copied := filepath.Join(req.Library.Path, move.To), filepath.Join(req.Library.Path, entry.Staging, move.From)
			content := staged
			if content == "" {
				was, err := os.ReadFile(library)
				must(t, err)
				content = string(was)
			}
			writeFile(t, copied, content)
			must(t, os.WriteFile(library, []byte("rewritten by a person"), 0o644))
			result, err := Apply(t.Context(), jobID, req, journal)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Files) != len(entry.Moves) || result.Files[at].Size != int64(len("rewritten by a person")) {
				t.Errorf("result %+v", result.Files)
			}
			if got := readTree(t, req.Library)[move.To]; got != "rewritten by a person" {
				t.Errorf("the library has %q", got)
			}
		})
	}
	t.Run("the video", func(t *testing.T) {
		req, journal, entry := finishedButNotCleaned(t)
		move := entry.Moves[len(entry.Moves)-1]
		staged := filepath.Join(req.Library.Path, entry.Staging, move.From)
		writeFile(t, staged, "the video")
		must(t, os.WriteFile(filepath.Join(req.Library.Path, move.To), []byte("something else"), 0o644))
		if _, err := Apply(t.Context(), jobID, req, journal); err == nil {
			t.Error("it reported success")
		}
		if _, err := os.Stat(staged); err != nil {
			t.Error(err)
		}
	})
}

// timeless returns files without their times, which differ between two runs, after checking that all have one.
func timeless(t *testing.T, files []File) []File {
	t.Helper()
	files = slices.Clone(files)
	for i := range files {
		if files[i].ModifiedAt.IsZero() {
			t.Errorf("nobody noted when %s was changed", files[i].Path)
		}
		files[i].ModifiedAt = time.Time{}
	}
	return files
}

func isSameResult(t *testing.T, a, b Result) bool {
	t.Helper()
	a.Files, b.Files = timeless(t, a.Files), timeless(t, b.Files)
	return reflect.DeepEqual(a, b)
}

// A share can give the two ends of a hard link different file numbers. An identical file
// supplied by somebody else then looks just like a link interrupted before unlinking.
func TestInterruptedLinkOnAShare(t *testing.T) {
	for _, linked := range []bool{true, false} {
		for _, undo := range []bool{true, false} {
			name := map[bool]string{true: "linked", false: "identical copy"}[linked]
			t.Run(name+map[bool]string{true: "/undo", false: "/finish"}[undo], func(t *testing.T) {
				req := stage(t, episode(), map[string]string{"media.mkv": "the video"})
				root, err := openLibrary(req.Library)
				must(t, err)
				defer func() { _ = root.Close() }()
				journal := &memoryJournal{}
				f := newFiler(root, journal)
				f.sameFile = func(fs.FileInfo, fs.FileInfo) bool { return false }
				entry := journalEntry{LibraryID: req.Library.ID, Staging: stagingDir(jobID, req.Media),
					Moves: []Move{{From: "media.mkv", To: "video.mkv", Size: 9, Kind: FileMedia}}}
				f.checkpoint = func(stage string) error {
					if stage == "linked" && linked || stage == "after journal" && !linked {
						return errCrash
					}
					return nil
				}
				ctx := t.Context()
				if _, err := f.carryOut(ctx, entry, false); !errors.Is(err, errCrash) {
					t.Fatal(err)
				}
				if !linked {
					writeFile(t, filepath.Join(req.Library.Path, "video.mkv"), "the video")
				}
				if undo {
					if err := f.undo(ctx, req.Library); !errors.Is(err, ErrFiled) {
						t.Fatalf("a video left in the library needs to be finished: %v", err)
					}
				}
				// Interrupt recovery too, after the first step that can dispose of staging.
				f.checkpoint = func(stage string) error {
					if stage == "unlinked" || stage == "cleaned" {
						return errCrash
					}
					return nil
				}
				if _, err := f.apply(ctx, jobID, req); !errors.Is(err, errCrash) {
					t.Fatal(err)
				}
				f.checkpoint = func(string) error { return nil }
				got, err := f.apply(ctx, jobID, req)
				must(t, err)
				if len(got.Files) != 1 || !got.Files[0].Found {
					t.Fatalf("claimed an unproven file: %+v", got.Files)
				}
				_, err = Remove(req.Library, got.Files)
				must(t, err)
				if tree := readTree(t, req.Library); len(tree) != 1 || tree["video.mkv"] != "the video" {
					t.Fatalf("after deletion: %q", tree)
				}
			})
		}
	}
}

// A power cut may restore the staging name even though the journal remembers the unlink.
func TestShareJournalAheadOfDisk(t *testing.T) {
	for _, contents := range []string{"the video", "not video"} {
		t.Run(contents, func(t *testing.T) {
			req, journal, entry := finishedButNotCleaned(t)
			move := entry.Moves[len(entry.Moves)-1]
			from := filepath.Join(req.Library.Path, entry.Staging, move.From)
			writeFile(t, from, contents)
			root, err := openLibrary(req.Library)
			must(t, err)
			defer func() { _ = root.Close() }()
			f := newFiler(root, journal)
			f.sameFile = func(fs.FileInfo, fs.FileInfo) bool { return false }
			_, err = f.apply(t.Context(), jobID, req)
			if contents != "the video" {
				if !errors.Is(err, ErrCollision) || readTree(t, req.Library)[entry.Staging+"/"+move.From] != contents {
					t.Errorf("lost the staged video or reported success: %v", err)
				}
				return
			}
			must(t, err)
			result, err := f.apply(t.Context(), jobID, req)
			must(t, err)
			if !result.Files[len(result.Files)-1].Found {
				t.Error("claimed the identical video on the next restart")
			}
		})
	}
}

// A write through the other name can change both files after we looked at their sizes.
func TestShareShortReadIsNotAMatch(t *testing.T) {
	req := stage(t, episode(), map[string]string{"media.mkv": "the video"})
	f := shareDisk.filer(t, req, &memoryJournal{}, -1)
	defer func() { _ = f.root.Close() }()
	from := stagingDir(jobID, req.Media) + "/media.mkv"
	must(t, f.link(from, "video.mkv"))
	a, err := f.root.Lstat(from)
	must(t, err)
	b, err := f.root.Lstat("video.mkv")
	must(t, err)
	writeFile(t, filepath.Join(req.Library.Path, "video.mkv"), "cut")
	if equal, err := f.equalContents(from, "video.mkv", a, b); equal || err == nil {
		t.Errorf("accepted a short read: %v, %v", equal, err)
	}
}
