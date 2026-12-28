package api

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestImportAgreement(t *testing.T) {
	w := newWorld(t)
	b := w.signedIn()
	lib, err := w.store.GetLibrary(t.Context(), 2)
	w.must(err)
	for _, name := range []string{"A [one].mp4", "B [two].mp4", "C [three].mp4"} {
		w.must(os.WriteFile(filepath.Join(lib.Path, name), []byte(name), 0600))
	}
	b.want(400, "POST", "/imports", ImportScan{2, "../outside", "youtube"}, nil)
	wait := func(id, phase string) ImportStatus {
		for until := time.Now().Add(20 * time.Second); time.Now().Before(until); {
			var s ImportStatus
			b.want(200, "GET", "/imports/"+id, nil, &s)
			if s.Phase == phase {
				return s
			}
			if s.Problem != "" {
				t.Fatal(s.Problem)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("import timed out")
		return ImportStatus{}
	}
	scan := func() string {
		var s ImportStatus
		b.want(200, "POST", "/imports", ImportScan{2, "", "youtube"}, &s)
		if rows := wait(s.ID, "ready").Entries; len(rows) != 3 || rows[0].VideoID != "one" || rows[1].Problem != "" {
			t.Fatal(rows)
		}
		return s.ID
	}
	id, other := scan(), scan()
	b.want(409, "POST", "/imports", ImportScan{2, "", "youtube"}, nil)
	b.want(400, "POST", "/imports/"+id, ImportChoice{[]int{0, 0}}, nil)
	b.want(400, "POST", "/imports/"+id, ImportChoice{[]int{4}}, nil)
	w.must(os.Remove(filepath.Join(lib.Path, "B [two].mp4")))
	b.want(200, "POST", "/imports/"+id, ImportChoice{[]int{0, 1}}, nil)
	result := wait(id, "done")
	if !result.Entries[0].Saved || result.Entries[1].Problem == "" || result.Entries[2].Saved {
		t.Fatal(result)
	}
	b.want(409, "POST", "/imports/"+id, ImportChoice{[]int{0}}, nil)
	b.want(200, "POST", "/imports/"+other, ImportChoice{[]int{0}}, nil)
	if wait(other, "done").Entries[0].Problem == "" {
		t.Fatal("imported twice")
	}
	item, err := w.store.FindItem(t.Context(), "youtube", "one")
	w.must(err)
	files, err := w.store.ListFiles(t.Context(), item.ID)
	w.must(err)
	if len(files) != 1 || !files[0].Found {
		t.Fatal(files)
	}
	b.want(200, "DELETE", "/imports/"+id, nil, nil)
	b.want(404, "GET", "/imports/"+id, nil, nil)
}
