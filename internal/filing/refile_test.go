package filing

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func TestRefileSidecars(t *testing.T) {
	ctx := t.Context()
	req := stage(t, episode(), download())
	result, err := Apply(ctx, jobID, req, &memoryJournal{})
	must(t, err)
	lib := req.Library
	req.ShowFolder = "A new name [UCxxxx]"
	plan, err := (MoveFS{}).RefilePlan(lib, req, result.Files, false)
	must(t, err)
	if len(plan) != len(result.Files) || plan[len(plan)-1].Source.Kind != FileMedia {
		t.Fatal(plan)
	}
	for _, m := range plan {
		if m.Content != nil {
			t.Fatal("rewrote an unchanged NFO", m.To)
		}
	}
	req.Media.Title = "A different title"
	plan, err = (MoveFS{}).RefilePlan(lib, req, result.Files, false)
	must(t, err)
	changed := 0
	for _, m := range plan {
		if m.Content != nil {
			changed++
			if m.Source.Shared || !strings.Contains(string(m.Content), req.Media.Title) {
				t.Fatal(m)
			}
		}
	}
	if changed != 1 {
		t.Fatal(changed)
	}
	j := &memoryJournal{}
	linked := 0
	filed, err := (MoveFS{}).Refile(ctx, lib, lib, plan, j, func(step string) {
		if step != "move renamed" {
			return
		}
		linked++
		if linked < len(plan)+changed {
			if _, e := os.Stat(filepath.Join(lib.Path, plan[len(plan)-1].To)); !os.IsNotExist(e) {
				t.Fatal("video visible before sidecars")
			}
		}
	})
	must(t, err)
	if linked != len(plan)+changed {
		t.Fatal(linked)
	}
	_, err = (MoveFS{}).VerifyTransfer(ctx, lib, lib, plan, j)
	must(t, err)
	must(t, (MoveFS{}).FinishRefile(ctx, lib, lib, plan, j, true))
	for _, f := range filed {
		if f.Kind == FileSubtitle {
			data, e := os.ReadFile(filepath.Join(lib.Path, f.Path))
			must(t, e)
			if !strings.HasSuffix(f.Path, ".en.srt") || string(data) != "subs" {
				t.Fatal(f)
			}
			return
		}
	}
	t.Fatal("lost subtitles")
}

func TestRefileForeignOrMissingDisk(t *testing.T) {
	req := stage(t, episode(), download())
	result, err := Apply(t.Context(), jobID, req, &memoryJournal{})
	must(t, err)
	lib := req.Library
	req.ShowFolder = "Another [ID]"
	file := &result.Files[0]
	file.Found = true
	if _, err = (MoveFS{}).RefilePlan(lib, req, result.Files, false); err == nil {
		t.Fatal("foreign file")
	}
	file.Found = false
	file.ModifiedAt = file.ModifiedAt.Add(time.Millisecond)
	if _, err = (MoveFS{}).RefilePlan(lib, req, result.Files, false); err == nil {
		t.Fatal("changed time")
	}
	file.ModifiedAt = file.ModifiedAt.Add(-time.Millisecond)
	must(t, os.Remove(filepath.Join(lib.Path, MarkerName)))
	if _, err = (MoveFS{}).RefilePlan(lib, req, result.Files, false); !errors.Is(err, ErrNotMounted) {
		t.Fatal(err)
	}
}

func TestRefileCapitals(t *testing.T) {
	ctx := t.Context()
	req := stage(t, episode(), download())
	r, err := Apply(ctx, jobID, req, &memoryJournal{})
	must(t, err)
	req.Media.Title = strings.ToUpper(req.Media.Title)
	var files []File
	for _, file := range r.Files {
		if !file.Shared {
			files = append(files, file)
		}
	}
	plan, err := (MoveFS{}).RefilePlan(req.Library, req, files, false)
	must(t, err)
	if len(plan) == 0 {
		t.Fatal("unchanged")
	}
	j := &memoryJournal{}
	_, err = (MoveFS{}).Refile(ctx, req.Library, req.Library, plan, j, func(string) {})
	must(t, err)
	must(t, (MoveFS{}).FinishRefile(ctx, req.Library, req.Library, plan, j, true))
	for _, m := range plan {
		entries, err := os.ReadDir(filepath.Dir(filepath.Join(req.Library.Path, m.To)))
		must(t, err)
		found := false
		for _, e := range entries {
			if e.Name() == filepath.Base(m.To) {
				found = true
			}
		}
		if !found {
			t.Fatal(m.To)
		}
	}
}

func TestRefileAmbiguous(t *testing.T) {
	for _, which := range []string{"both", "neither", "clock correction"} {
		t.Run(which, func(t *testing.T) {
			ctx := t.Context()
			lib := model.Library{ID: 1, Path: t.TempDir()}
			must(t, InitLibrary(lib.Path))
			old := filepath.Join(lib.Path, "old")
			newName := filepath.Join(lib.Path, "new")
			data := []byte("unchanged")
			stamp := time.Now().Truncate(time.Second)
			put := func(name string, offset time.Duration) {
				must(t, os.WriteFile(name, data, 0644))
				must(t, os.Chtimes(name, stamp, stamp.Add(offset)))
			}
			if which == "both" {
				put(old, 0)
			}
			if which != "neither" {
				put(newName, time.Second)
			}
			transfers := []Transfer{{Source: File{Path: "old", Kind: FileMedia, Size: int64(len(data)), ModifiedAt: stamp}, To: "new"}}
			j := &memoryJournal{}
			entry := journalEntry{LibraryID: 1, Staging: ".dlish/move-test", Pending: true}
			entry.Moves = operations(true, transfers, entry.Staging)
			entry.Moves[0].Digest = fmt.Sprintf("%x", sha256.Sum256(data))
			j.entry, _ = json.Marshal(entry)
			before := string(j.entry)
			disk := MoveFS{}
			_, err := disk.Refile(ctx, lib, lib, transfers, j, func(string) {})
			if which == "clock correction" {
				must(t, err)
				must(t, disk.FinishRefile(ctx, lib, lib, transfers, j, true))
				return
			}
			if err == nil || !strings.Contains(err.Error(), "both old and new") {
				t.Fatal(err)
			}
			if err = disk.FinishRefile(ctx, lib, lib, transfers, j, false); err == nil || string(j.entry) != before {
				t.Fatal("lost ambiguous journal", err)
			}
			for _, name := range []string{old, newName} {
				b, e := os.ReadFile(name)
				if which == "both" && string(b) != string(data) || which == "neither" && !os.IsNotExist(e) {
					t.Fatal(name, e)
				}
			}
		})
	}
}
