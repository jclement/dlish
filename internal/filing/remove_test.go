package filing

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// filed files the usual download in a library, with prepare called on it first.
func filed(t *testing.T, req Request, prepare func(model.Library)) (model.Library, Result) {
	t.Helper()
	req = stage(t, req, download())
	if prepare != nil {
		prepare(req.Library)
	}
	result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
	var already *AlreadyFiledError
	if errors.As(err, &already) {
		return req.Library, Result{Files: already.Files}
	}
	if err != nil {
		t.Fatal(err)
	}
	return req.Library, result
}

func own(files []File) []File {
	return slices.DeleteFunc(slices.Clone(files), func(file File) bool { return file.Shared })
}

func TestRemove(t *testing.T) {
	const show, base = "Copper Kettle [UCxxxx]", "Copper Kettle [UCxxxx]/Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"
	library, result := filed(t, episode(), nil)
	left, err := Remove(library, own(result.Files))
	if err != nil || len(left) != 0 {
		t.Fatalf("left %+v, %v", left, err)
	}
	// What the show shares stays, and the empty season goes.
	tree := readTree(t, library)
	if len(tree) != 2 || tree[show+"/poster.jpg"] == "" || tree[show+"/tvshow.nfo"] == "" {
		t.Errorf("tree = %q", tree)
	}
	if _, err := os.Stat(filepath.Join(library.Path, filepath.Dir(base))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty season is still there: %v", err)
	}
	if left, err := Remove(library, own(result.Files)); err != nil || len(left) != 0 {
		t.Errorf("again: %+v, %v", left, err)
	}
}

func TestRemoveLeavesWhatIsNotOurs(t *testing.T) {
	const base = "Copper Kettle [UCxxxx]/Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"
	library, result := filed(t, episode(), nil)
	writeFile(t, filepath.Join(library.Path, base+".mkv"), "a better copy, put here by a person")
	writeFile(t, filepath.Join(library.Path, base+".fr.srt"), "a person's own subtitles")
	left, err := Remove(library, own(result.Files))
	if err != nil || len(left) != 1 || left[0].Path != base+".mkv" {
		t.Errorf("left %+v, %v", left, err)
	}
	if tree := readTree(t, library); tree[base+".mkv"] == "" || tree[base+".fr.srt"] == "" || tree[base+".jpg"] != "" {
		t.Errorf("tree = %q", tree)
	}
}

// An edit can leave the size as it was. Then the time tells, but not to the second.
func TestRemoveLeavesAnEditOfTheSameSize(t *testing.T) {
	library, result := filed(t, episode(), nil)
	files := own(result.Files)
	touch := func(file File, by time.Duration) {
		t.Helper()
		at := file.ModifiedAt.Add(by)
		if err := os.Chtimes(filepath.Join(library.Path, file.Path), at, at); err != nil {
			t.Fatal(err)
		}
	}
	for _, file := range files {
		if file.ModifiedAt.IsZero() {
			t.Fatalf("nobody noted when %s was changed", file.Path)
		}
	}
	video := len(files) - 1
	touch(files[0], 2*time.Second) // as a network share rounds it
	touch(files[video], 3*time.Second)
	fates, _, err := Examine(library, files)
	if err != nil || fates[0] != FateGoes || fates[video] != FateStays {
		t.Errorf("fates %v, %v", fates, err)
	}
	if left, err := Remove(library, files); err != nil || len(left) != 1 || left[0] != files[video] {
		t.Errorf("left %+v, %v", left, err)
	}
	if fates, _, err = Examine(library, files); err != nil || fates[0] != FateGone {
		t.Errorf("fates %v, %v", fates, err)
	}
	// Of a file from before dlish noted the time, only the size tells.
	files[video].ModifiedAt = time.Time{}
	if left, err := Remove(library, files); err != nil || len(left) != 0 {
		t.Errorf("left %+v, %v", left, err)
	}
}

// A symlink can lead to a file of someone else's.
func TestRemoveDoesNotFollowSymlinks(t *testing.T) {
	library, result := filed(t, episode(), nil)
	video := filepath.Join(library.Path, result.Files[len(result.Files)-1].Path)
	elsewhere := filepath.Join(t.TempDir(), "precious")
	writeFile(t, elsewhere, "the video")
	if err := errors.Join(os.Remove(video), os.Symlink(elsewhere, video)); err != nil {
		t.Fatal(err)
	}
	// Its own size must not be what saves it.
	files := own(result.Files)
	link, err := os.Lstat(video)
	if err != nil {
		t.Fatal(err)
	}
	files[len(files)-1].Size, files[len(files)-1].ModifiedAt = link.Size(), link.ModTime()
	if left, err := Remove(library, files); err != nil || len(left) != 1 {
		t.Errorf("left %+v, %v", left, err)
	}
	if _, err := os.Lstat(video); err != nil {
		t.Errorf("the link itself is gone: %v", err)
	}
	if _, err := os.Stat(elsewhere); err != nil {
		t.Error(err)
	}
	if left, err := Remove(library, []File{{Path: "../precious", Size: 9}}); err == nil {
		t.Errorf("a path outside the library was accepted, and left %+v", left)
	}
}

// Files that were in the library before dlish came to them are not dlish's to delete.
func TestFoundFilesStay(t *testing.T) {
	const base = "Copper Kettle [UCxxxx]/Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"
	put := func(files map[string]string) func(model.Library) {
		return func(library model.Library) {
			for name, content := range files {
				writeFile(t, filepath.Join(library.Path, base+name), content)
			}
		}
	}
	info := `{"id":"dQx3","extractor_key":"Youtube"}`
	for name, test := range map[string]struct {
		there map[string]string
		want  int // files left
	}{
		"the same video":      {map[string]string{".mkv": "older copy", ".info.json": info}, 2},
		"sidecars of it":      {map[string]string{".info.json": info, ".en.srt": "corrected"}, 2},
		"the show's own file": {nil, 0},
	} {
		library, result := filed(t, episode(), put(test.there))
		left, err := Remove(library, own(result.Files))
		if err != nil || len(left) != test.want {
			t.Errorf("%s: left %+v, %v", name, left, err)
		}
		tree := readTree(t, library)
		for file, content := range test.there {
			if tree[base+file] != content {
				t.Errorf("%s: %s is now %q", name, file, tree[base+file])
			}
		}
	}
}

func TestRemoveFromAnUnmountedLibrary(t *testing.T) {
	library, result := filed(t, episode(), nil)
	if err := os.Remove(filepath.Join(library.Path, MarkerName)); err != nil {
		t.Fatal(err)
	}
	if _, err := Remove(library, own(result.Files)); !errors.Is(err, ErrNotMounted) {
		t.Errorf("err = %v", err)
	}
	if tree := readTree(t, library); len(tree) != 7 {
		t.Errorf("tree = %q", tree)
	}
}

func TestRemoveShow(t *testing.T) {
	const show = "Copper Kettle [UCxxxx]"
	library, result := filed(t, episode(), nil)
	shared := slices.DeleteFunc(slices.Clone(result.Files), func(file File) bool { return !file.Shared })
	for i := range shared {
		shared[i].Shared = false // as the show's own record has them
	}
	names, err := ShowFiles(library, show)
	if err != nil || !slices.Equal(names, []string{show + "/tvshow.nfo", show + "/poster.jpg"}) {
		t.Errorf("found %q, %v", names, err)
	}
	if _, err := Remove(library, own(result.Files)); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(library.Path, show, "notes.txt")
	writeFile(t, mine, "a person's own")
	if left, err := RemoveShow(library, show, shared); err != nil || len(left) != 0 {
		t.Errorf("left %+v, %v", left, err)
	}
	if tree := readTree(t, library); len(tree) != 1 || tree[show+"/notes.txt"] == "" {
		t.Errorf("tree = %q", tree)
	}
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	if _, err := RemoveShow(library, show, shared); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(library.Path, show)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the empty folder is still there: %v", err)
	}
	if names, err := ShowFiles(library, show); err != nil || len(names) != 0 {
		t.Errorf("found %q, %v", names, err)
	}
}

// One folder that leads elsewhere, or that nobody may read, says nothing about the other files.
func TestExamineGoesOnAfterAFileItCannotSee(t *testing.T) {
	library, result := filed(t, episode(), nil)
	files := own(result.Files)
	video := files[len(files)-1]
	if err := os.Symlink(t.TempDir(), filepath.Join(library.Path, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	unseen := File{Path: "elsewhere/video.mkv", Kind: FileMedia, Size: 1}
	fates, why, err := Examine(library, []File{unseen, video})
	if err != nil || why == nil || !slices.Equal(fates, []Fate{FateUnseen, FateGoes}) {
		t.Errorf("fates %v, %v, %v", fates, why, err)
	}
	if found, err := ShowFiles(library, "elsewhere"); err != nil || len(found) != 0 {
		t.Errorf("a show's files: %q, %v", found, err)
	}
	if err := os.Remove(filepath.Join(library.Path, MarkerName)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Examine(library, []File{video}); !errors.Is(err, ErrNotMounted) {
		t.Errorf("without the disk: %v", err)
	}
}

func TestIsAny(t *testing.T) {
	library, result := filed(t, episode(), nil)
	name := result.Files[0].Path
	if err := os.Link(filepath.Join(library.Path, name), filepath.Join(library.Path, "SAME.mkv")); err != nil {
		t.Fatal(err)
	}
	inner := model.Library{Name: "Inner", Path: filepath.Join(library.Path, filepath.Dir(name))}
	if err := InitLibrary(inner.Path); err != nil {
		t.Fatal(err)
	}
	away := model.Library{Name: "Away", Path: filepath.Join(t.TempDir(), "away")}
	for title, test := range map[string]struct {
		file         string
		others       []Place
		want, isAway bool
	}{
		"another name":        {"SAME.mkv", []Place{{library, "gone.mkv"}, {library, name}}, true, false},
		"another file":        {"SAME.mkv", []Place{{library, "gone.mkv"}, {library, result.Files[1].Path}}, false, false},
		"no others":           {"SAME.mkv", nil, false, false},
		"gone":                {"gone.mkv", []Place{{library, name}}, false, false},
		"in a library in it":  {name, []Place{{inner, filepath.Base(name)}}, true, false},
		"in one that is away": {name, []Place{{away, name}}, false, true},
	} {
		local := SameFile(os.SameFile)
		share := SameFile(func(os.FileInfo, os.FileInfo) bool { return false })
		for _, check := range []func(Place, []Place) (bool, error){local.IsAny, local.MayBeAny, share.MayBeAny} {
			got, err := check(Place{library, test.file}, test.others)
			if got != test.want || errors.Is(err, ErrNotMounted) != test.isAway || err != nil && !test.isAway {
				t.Errorf("%s: %v, %v", title, got, err)
			}
		}
	}
}

func TestShareProtectsWithoutClaiming(t *testing.T) {
	library, result := filed(t, episode(), nil)
	file := result.Files[0]
	old, next := Place{library, file.Path}, Place{library, "copy"}
	copyPath := filepath.Join(library.Path, next.Path)
	writeFile(t, copyPath, string(make([]byte, file.Size)))
	for _, same := range []SameFile{os.SameFile, func(os.FileInfo, os.FileInfo) bool { return false }} {
		for _, delta := range []int{-3, -2, 0, 2, 3} {
			stamp := file.ModifiedAt.Add(time.Duration(delta) * time.Second)
			must(t, os.Chtimes(copyPath, stamp, stamp))
			others := []Place{next}
			used, err := same.MayBeAny(old, others)
			must(t, err)
			own, err := same.IsAny(old, others)
			must(t, err)
			if used != (delta >= -2 && delta <= 2) || own {
				t.Errorf("%d seconds apart: protected %v, claimed %v", delta, used, own)
			}
		}
	}
}
