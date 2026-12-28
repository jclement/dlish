package filing

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const filedBase = "Copper Kettle [UCxxxx]/Season 2026/Copper Kettle - S2026E122601 - Descaling [dQx3]"

// withSubtitles files the usual video and then stages what a search for subtitles found.
func withSubtitles(t *testing.T, found map[string]string) (Request, map[string]string) {
	t.Helper()
	req := stage(t, episode(), download())
	if _, err := applyWithCrash(t, req, &memoryJournal{}, localDisk, -1); err != nil { // quicker than Apply, as it does not flush
		t.Fatal(err)
	}
	before := readTree(t, req.Library)
	return stage(t, req, found), before
}

func addSubtitles(t *testing.T, req Request, journal Journal) ([]File, error) {
	t.Helper()
	return AddSubtitles(t.Context(), jobID, req.Library, req.Media, filedBase+".mkv", journal)
}

func TestAddSubtitles(t *testing.T) {
	// The video has English ones already. The rest is what must never leave staging.
	req, before := withSubtitles(t, map[string]string{"media.en.srt": "other subs", "media.fr.srt": "sous-titres", "media.de.srt": "",
		"media.mkv": "another video", "media.info.json": "{}", "media.xx.desktop": "[Desktop Entry]", "media.fr.vtt.part": "half"})
	files, err := addSubtitles(t, req, &memoryJournal{})
	must(t, err)
	want := maps.Clone(before)
	want[filedBase+".fr.srt"] = "sous-titres"
	if tree := readTree(t, req.Library); !maps.Equal(tree, want) {
		t.Errorf("tree = %q", tree)
	}
	found := map[string]bool{}
	for _, file := range files {
		if file.Kind != FileSubtitle || file.ModifiedAt.IsZero() || file.Size == 0 {
			t.Errorf("file %+v", file)
		}
		found[strings.TrimPrefix(file.Path, filedBase)] = file.Found
	}
	if !maps.Equal(found, map[string]bool{".en.srt": true, ".fr.srt": false}) {
		t.Errorf("found before = %v", found)
	}
}

func TestAddSubtitlesFindsNothing(t *testing.T) {
	req, before := withSubtitles(t, nil)
	if files, err := addSubtitles(t, req, &memoryJournal{}); err != nil || len(files) != 0 {
		t.Errorf("files %+v, %v", files, err)
	}
	if tree := readTree(t, req.Library); !maps.Equal(tree, before) {
		t.Errorf("tree = %q", tree)
	}
	if _, err := os.Stat(filepath.Join(req.Library.Path, filepath.FromSlash(stagingDir(jobID, req.Media)))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("staging is still there: %v", err)
	}
}

func TestAddSubtitlesWithoutTheVideo(t *testing.T) {
	req, _ := withSubtitles(t, map[string]string{"media.fr.srt": "sous-titres"})
	must(t, os.Remove(filepath.Join(req.Library.Path, filedBase+".mkv")))
	if _, err := addSubtitles(t, req, &memoryJournal{}); !errors.Is(err, ErrVideoGone) {
		t.Errorf("err = %v", err)
	}
}

// Stop at every checkpoint in turn, then go on, or take it back. Files that dlish placed stay its own. As with
// downloads, the one step that was interrupted can stay in doubt, and then its file is left alone.
func TestAddSubtitlesAfterACrash(t *testing.T) {
	found := map[string]string{"media.en.srt": "other subs", "media.fr.srt": "sous-titres", "media.nl.srt": "ondertitels"}
	for _, disk := range testDisks {
		for at := 0; ; at++ {
			req, before := withSubtitles(t, found)
			journal := &memoryJournal{}
			_, err := subtitlesWithCrash(t, req, journal, disk, at)
			if err == nil {
				if at < 4 {
					t.Errorf("only %d checkpoints", at)
				}
				break
			}
			if !errors.Is(err, errCrash) {
				t.Fatal(err)
			}
			saved := slices.Clone(journal.entry)
			hidden := disk.hiddenLink(t, req, journal)
			files, err := subtitlesWithCrash(t, req, journal, disk, -1)
			must(t, err)
			tree := readTree(t, req.Library)
			if len(files) != 3 || len(tree) != len(before)+2 || tree[filedBase+".en.srt"] != "subs" || tree[filedBase+".fr.srt"] != "sous-titres" {
				t.Fatalf("crash at %d: files %+v, tree %q", at, files, tree)
			}
			for _, file := range files {
				if file.Found != (strings.HasSuffix(file.Path, ".en.srt") || file.Path == hidden) {
					t.Errorf("crash at %d: %+v", at, file)
				}
			}
			if saved == nil {
				continue // nothing had begun
			}
			req, before = withSubtitles(t, found)
			journal = &memoryJournal{}
			_, err = subtitlesWithCrash(t, req, journal, disk, at)
			if !errors.Is(err, errCrash) {
				t.Fatal(err)
			}
			must(t, disk.undo(t, req, journal))
			must(t, DiscardStaging(req.Library, jobID, req.Media))
			tree = readTree(t, req.Library)
			for name, content := range before {
				if tree[name] != content {
					t.Errorf("crash at %d, taken back: %s = %q", at, name, tree[name])
				}
			}
			if len(tree) > len(before)+1 {
				t.Errorf("crash at %d, taken back: %q", at, slices.Sorted(maps.Keys(tree)))
			}
		}
	}
}

// subtitlesWithCrash is AddSubtitles that stops dead at a checkpoint, as applyWithCrash does.
func subtitlesWithCrash(t *testing.T, req Request, journal Journal, disk testDisk, at int) ([]File, error) {
	t.Helper()
	filer := disk.filer(t, req, journal, at)
	defer func() { _ = filer.root.Close() }()
	return filer.addSubtitles(context.Background(), stagingDir(jobID, req.Media), req.Library, filedBase+".mkv")
}

func TestClaimLeavesEmptySubtitle(t *testing.T) {
	req, _ := withSubtitles(t, map[string]string{"media.en.srt": "replacement"})
	name := filepath.Join(req.Library.Path, filedBase+".en.srt")
	must(t, os.Truncate(name, 0))
	files, err := addSubtitles(t, req, &memoryJournal{})
	must(t, err)
	if data, err := os.ReadFile(name); err != nil || len(data) != 0 || len(files) != 1 || !files[0].Found || files[0].Size != 0 {
		t.Fatalf("existing subtitle %q, %v, %+v", data, err, files)
	}
}

func TestClaimReplacedBeforeRename(t *testing.T) {
	req, _ := withSubtitles(t, map[string]string{"media.fr.srt": "replacement"})
	name := filepath.Join(req.Library.Path, filedBase+".fr.srt")
	journal := &memoryJournal{}
	f := noLinks.filer(t, req, journal, -1)
	defer func() { _ = f.root.Close() }()
	f.checkpoint = func(step string) error {
		if step == "claimed" {
			must(t, os.Remove(name))
			must(t, os.WriteFile(name, nil, 0600))
		}
		return nil
	}
	_, err := f.addSubtitles(t.Context(), stagingDir(jobID, req.Media), req.Library, filedBase+".mkv")
	if err != nil && !errors.Is(err, ErrCollision) {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(name); err != nil || len(data) != 0 {
		t.Fatal("replaced a stranger's file", string(data), err)
	}
}
