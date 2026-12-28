package filing

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
)

func TestClaimInterrupted(t *testing.T) {
	want := stage(t, episode(), download())
	result, err := applyWithCrash(t, want, &memoryJournal{}, localDisk, -1)
	must(t, err)
	tree := readTree(t, want.Library)
	for _, disk := range testDisks {
		for _, fault := range []string{"empty", "prefix", "zeros", "full"} {
			t.Run(string(disk)+"/"+fault, func(t *testing.T) {
				for step := range result.Files {
					req, j := stage(t, episode(), download()), &memoryJournal{}
					f := disk.filer(t, req, j, -1)
					link := f.link
					n := 0
					f.link = func(a, b string) error {
						n++
						if n == step+1 {
							return errors.ErrUnsupported
						}
						return link(a, b)
					}
					f.checkpoint = func(point string) error {
						if point != "claimed" || n != step+1 {
							return nil
						}
						var e journalEntry
						must(t, json.Unmarshal(j.entry, &e))
						m := e.Moves[step]
						data := ""
						switch fault {
						case "prefix":
							data = m.Claim[:4]
						case "zeros":
							data = strings.Repeat("\x00", len(m.Claim))
						}
						must(t, f.root.WriteFile(m.To, []byte(data), 0600))
						return errCrash
					}
					if fault == "full" {
						f.writeMarker = func(file *os.File, s string) (int, error) {
							if n == step+1 {
								return 0, syscall.ENOSPC
							}
							return file.WriteString(s)
						}
					}
					_, err := f.apply(t.Context(), jobID, req)
					must(t, f.root.Close())
					if fault == "full" {
						if !errors.Is(err, syscall.ENOSPC) {
							t.Fatalf("move %d: %v", step, err)
						}
						if _, err := os.Stat(filepath.Join(req.Library.Path, result.Files[step].Path)); !os.IsNotExist(err) {
							t.Errorf("move %d left its claim", step)
						}
					} else if !errors.Is(err, errCrash) {
						t.Fatal(step, err)
					}
					_, err = applyWithCrash(t, req, j, disk, -1)
					if err != nil || !reflect.DeepEqual(readTree(t, req.Library), tree) {
						t.Errorf("move %d: incomplete recovery: %v", step, err)
					}
				}
			})
		}
	}
}

func TestClaimLegacyJournal(t *testing.T) {
	for _, disk := range testDisks {
		t.Run(string(disk), func(t *testing.T) {
			for at := 0; ; at++ {
				req, j := stage(t, episode(), download()), &memoryJournal{}
				_, err := applyWithCrash(t, req, j, disk, at)
				if err == nil {
					if at < 28 {
						t.Fatal(at)
					}
					break
				}
				if !errors.Is(err, errCrash) {
					t.Fatal(err)
				}
				if j.entry != nil {
					var e journalEntry
					must(t, json.Unmarshal(j.entry, &e))
					for i, m := range e.Moves {
						name := filepath.Join(req.Library.Path, m.To)
						if b, err := os.ReadFile(name); err == nil && string(b) == m.Claim {
							must(t, os.Truncate(name, 0))
						}
						e.Moves[i].Claim = ""
						e.Moves[i].Free = false
					}
					j.entry, err = json.Marshal(e)
					must(t, err)
				}
				got, err := applyWithCrash(t, req, j, disk, -1)
				if err != nil {
					t.Errorf("point %d: %v", at, err)
					continue
				}
				for _, f := range got.Files {
					if !f.Shared && f.Size == 0 {
						t.Errorf("point %d left %s empty", at, f.Path)
					}
				}
			}
		})
	}
}
