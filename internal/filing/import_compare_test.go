package filing

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jclement/dlish/internal/model"
)

func TestImportPieces(t *testing.T) {
	lib := model.Library{Path: t.TempDir()}
	must(t, InitLibrary(lib.Path))
	a, b := Place{lib, "one"}, Place{lib, "two"}
	put := func(p Place, data string) {
		name := filepath.Join(lib.Path, p.Path)
		writeFile(t, name, data)
		at := time.Unix(1700000000, 0)
		must(t, os.Chtimes(name, at, at))
	}
	data := strings.Repeat("x", 1<<20)
	put(a, data)
	share := func(os.FileInfo, os.FileInfo) bool { return false }
	for i, at := range []int{0, len(data) / 2, len(data) - 1, len(data) / 4} {
		put(b, data[:at]+"y"+data[at+1:])
		checks := ImportChecks{}
		alias, equal, err := checks.Compare(t.Context(), share, a, b)
		must(t, err)
		if alias || equal {
			t.Fatal("missed difference", at)
		}
		for j, sum := range checks[a].sums {
			if (sum != nil) != (j <= i) {
				t.Fatalf("difference at %d: unexpected reads for piece %d", at, j)
			}
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := (ImportChecks{}).Compare(ctx, share, a, b); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	remove := func(os.FileInfo, os.FileInfo) bool {
		must(t, os.Remove(filepath.Join(lib.Path, b.Path)))
		return false
	}
	if _, _, err := (ImportChecks{}).Compare(t.Context(), remove, a, b); err == nil {
		t.Fatal("ignored a read failure")
	}
}
