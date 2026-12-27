//go:build live

package updater

import (
	"os/exec"
	"testing"

	"github.com/jclement/dlish/internal/egress"
)

// TestLiveUpdate installs the real nightly over the yt-dlp on PATH, signature, trial and all. It
// downloads about 50 MB:
//
//	go test -tags live -run Live -v ./internal/updater
func TestLiveUpdate(t *testing.T) {
	floor, err := exec.LookPath("yt-dlp")
	if err != nil {
		t.Skip("yt-dlp is not installed")
	}
	proxy, err := egress.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = proxy.Close() })
	u, err := Open(t.Context(), Config{Dir: t.TempDir(), FloorBin: floor, ProxyURL: proxy.URL()})
	if err != nil {
		t.Fatal(err)
	}
	got, switched, err := u.Update(t.Context())
	if err != nil || !switched {
		t.Fatalf("update: %+v, %v, %v", got, switched, err)
	}
	t.Logf("from %s to %s", u.Status().Floor, got.Version)
	if back, err := u.Rollback(u.Status().Current, "test"); err != nil || back.Version != u.Status().Floor {
		t.Errorf("rollback: %+v, %v", back, err)
	}
}
