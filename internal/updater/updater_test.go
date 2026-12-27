package updater

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
)

const (
	floorVersion = "2026.12.01"
	testAsset    = "yt-dlp_test.zip"
)

// fakeYtdlp is a script that passes the trial as the given version. extra runs first.
func fakeYtdlp(version, extra string) string {
	return `#!/bin/sh
` + extra + `
for last; do :; done
case "$last" in
--version) echo ` + version + ` ;;
*/clip.mp4) echo '{}' > media.info.json; echo clip > media.mkv ;;
*) echo '{"id": "1", "url": "https://cdn.test/1"}' ;;
esac
`
}

const offline = `case "$*" in *probe.test*) echo 'ERROR: timed out' >&2; exit 1;; esac`

// fakeGitHub publishes releases signed with a key made for the test.
type fakeGitHub struct {
	t       *testing.T
	signer  *openpgp.Entity
	server  *httptest.Server
	files   map[string][]byte
	latest  map[Channel]string
	fetches atomic.Int32 // archives downloaded
}

func newFakeGitHub(t *testing.T) *fakeGitHub {
	t.Helper()
	signer, err := openpgp.NewEntity("test", "", "test@example.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	hub := &fakeGitHub{t: t, signer: signer, files: map[string][]byte{}, latest: map[Channel]string{}}
	hub.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for channel, repository := range repositories {
			if r.URL.Path == "/"+repository+"/releases/latest" {
				http.Redirect(w, r, "/"+repository+"/releases/tag/"+hub.latest[channel], http.StatusFound)
				return
			}
		}
		data, found := hub.files[r.URL.Path]
		if !found {
			http.NotFound(w, r)
			return
		}
		if strings.HasSuffix(r.URL.Path, ".zip") {
			hub.fetches.Add(1)
		}
		_, _ = w.Write(data)
	}))
	t.Cleanup(hub.server.Close)
	return hub
}

// publish makes a release the newest of its channel.
func (hub *fakeGitHub) publish(channel Channel, version, script string) {
	hub.t.Helper()
	archive := zipOf(hub.t, zipEntry{"yt-dlp_test", script, 0o755}, zipEntry{"_internal/lib.txt", "lib", 0o644})
	hub.publishArchive(channel, version, archive)
}

func (hub *fakeGitHub) publishArchive(channel Channel, version string, archive []byte) {
	hub.t.Helper()
	sum := sha256.Sum256(archive)
	sums := []byte(strings.Repeat("0", 64) + "  yt-dlp\n" + hex.EncodeToString(sum[:]) + "  " + testAsset + "\n")
	var signature bytes.Buffer
	if err := openpgp.DetachSign(&signature, hub.signer, bytes.NewReader(sums), nil); err != nil {
		hub.t.Fatal(err)
	}
	hub.latest[channel] = version
	hub.files[hub.path(channel, version, testAsset)] = archive
	hub.files[hub.path(channel, version, "SHA2-256SUMS")] = sums
	hub.files[hub.path(channel, version, "SHA2-256SUMS.sig")] = signature.Bytes()
}

func (hub *fakeGitHub) path(channel Channel, version, name string) string {
	return "/" + repositories[channel] + "/releases/download/" + version + "/" + name
}

type zipEntry struct {
	name, content string
	mode          os.FileMode
}

func zipOf(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, entry := range entries {
		header := &zip.FileHeader{Name: entry.name, Method: zip.Deflate}
		header.SetMode(entry.mode)
		file, err := writer.CreateHeader(header)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(entry.content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// openTest opens an updater on dir whose floor is a script with the given behaviour.
func (hub *fakeGitHub) openTest(dir, version, floorExtra string) *Updater {
	hub.t.Helper()
	floor := filepath.Join(hub.t.TempDir(), "yt-dlp")
	if err := os.WriteFile(floor, []byte(fakeYtdlp(version, floorExtra)), 0o755); err != nil {
		hub.t.Fatal(err)
	}
	u, err := open(hub.t.Context(), Config{
		Dir: dir, FloorBin: floor, ProxyURL: "http://127.0.0.1:1", ProbeURL: "https://probe.test/v",
	}, releases{
		client: hub.server.Client(), baseURL: hub.server.URL, asset: testAsset,
		keys: verifier{keys: openpgp.EntityList{hub.signer}, fingerprint: hex.EncodeToString(hub.signer.PrimaryKey.Fingerprint)},
	})
	if err != nil {
		hub.t.Fatal(err)
	}
	return u
}

func mustUpdate(t *testing.T, u *Updater, want string) {
	t.Helper()
	got, switched, err := u.Update(t.Context())
	if err != nil || !switched || got.Version != want {
		t.Fatalf("update gave %s, %v, %v; want a switch to %s", got.Version, switched, err, want)
	}
	if _, err := os.Stat(got.Path); err != nil {
		t.Fatalf("the current version is not on disk: %v", err)
	}
}

func folders(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		if entry.Name() != stateFile {
			names = append(names, entry.Name())
		}
	}
	return names
}

// ---- Life of a version ----

func TestUpdateSwitchesAndSurvivesRestart(t *testing.T) {
	hub, dir := newFakeGitHub(t), t.TempDir()
	hub.publish(Nightly, "2026.12.02.100000", fakeYtdlp("2026.12.02.100000", ""))
	u := hub.openTest(dir, floorVersion, "")
	if current, release := u.Use(); current.Version != floorVersion {
		t.Errorf("a new install runs %s, want the floor", current.Version)
	} else {
		release()
	}
	mustUpdate(t, u, "2026.12.02.100000")
	if _, switched, err := u.Update(t.Context()); switched || err != nil {
		t.Errorf("a second update: %v, %v; want nothing to do", switched, err)
	}

	if got := hub.openTest(dir, floorVersion, "").Status(); got.Current != "2026.12.02.100000" || got.Channel != Nightly {
		t.Errorf("after a restart: %+v", got)
	}
	// A newer image replaces anything older than its own yt-dlp.
	if got := hub.openTest(dir, "2026.12.03", "").Status(); got.Current != "2026.12.03" || len(folders(t, dir)) != 0 {
		t.Errorf("after an image update: %+v, folders %v", got, folders(t, dir))
	}
}

func TestKeepsThreeVersionsAndThoseInUse(t *testing.T) {
	hub, dir := newFakeGitHub(t), t.TempDir()
	u := hub.openTest(dir, floorVersion, "")
	var releaseOldest func()
	for day := 2; day <= 6; day++ {
		version := fmt.Sprintf("2026.12.%02d.1", day)
		hub.publish(Nightly, version, fakeYtdlp(version, ""))
		mustUpdate(t, u, version)
		if day == 2 {
			_, releaseOldest = u.Use()
		}
	}
	want := []string{"2026.12.02.1", "2026.12.04.1", "2026.12.05.1", "2026.12.06.1"}
	if got := folders(t, dir); !slices.Equal(got, want) {
		t.Errorf("folders while a job runs the oldest: %v, want %v", got, want)
	}
	releaseOldest()
	releaseOldest() // harmless
	if got := folders(t, dir); !slices.Equal(got, want[1:]) {
		t.Errorf("folders after that job: %v, want %v", got, want[1:])
	}
}

func TestRollback(t *testing.T) {
	hub := newFakeGitHub(t)
	u := hub.openTest(t.TempDir(), floorVersion, "")
	for _, version := range []string{"2026.12.02", "2026.12.03"} {
		hub.publish(Nightly, version, fakeYtdlp(version, ""))
		mustUpdate(t, u, version)
	}
	for _, want := range []string{"2026.12.02", floorVersion} {
		if got, err := u.Rollback(u.Status().Current, "too many failures"); err != nil || got.Version != want {
			t.Fatalf("rollback gave %s, %v; want %s", got.Version, err, want)
		}
	}
	if _, err := u.Rollback(u.Status().Current, "again"); !errors.Is(err, ErrNothingOlder) {
		t.Errorf("rollback from the floor: %v", err)
	}
	if _, switched, err := u.Update(t.Context()); switched || err != nil {
		t.Errorf("the rejected version came back: %v, %v", switched, err)
	}
	if got := u.Status().Rejected["2026.12.03"]; got != "too many failures" {
		t.Errorf("reason = %q", got)
	}
	hub.publish(Nightly, "2026.12.04", fakeYtdlp("2026.12.04", ""))
	mustUpdate(t, u, "2026.12.04")
}

func TestUsePrevious(t *testing.T) {
	hub, dir := newFakeGitHub(t), t.TempDir()
	u := hub.openTest(dir, floorVersion, "")
	if _, _, ok := u.UsePrevious(); ok {
		t.Error("the floor has a previous version")
	}
	want := floorVersion
	for _, version := range []string{"2026.12.02", "2026.12.03"} {
		hub.publish(Nightly, version, fakeYtdlp(version, ""))
		mustUpdate(t, u, version)
		bin, release, ok := u.UsePrevious()
		if !ok || bin.Version != want {
			t.Fatalf("before %s came %s, %v; want %s", version, bin.Version, ok, want)
		}
		if _, err := os.Stat(bin.Path); err != nil {
			t.Error(err)
		}
		release()
		want = version
	}
	if err := u.Pin(t.Context(), "2026.12.03"); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := u.UsePrevious(); ok {
		t.Error("a pinned version was second-guessed")
	}
}

func TestPin(t *testing.T) {
	hub := newFakeGitHub(t)
	u := hub.openTest(t.TempDir(), floorVersion, "")
	for _, version := range []string{"2026.12.02", "2026.12.03"} {
		hub.publish(Nightly, version, fakeYtdlp(version, ""))
	}
	if err := u.Pin(t.Context(), "2026.12.02"); err != nil {
		t.Fatal(err)
	}
	if got, switched, err := u.Update(t.Context()); switched || err != nil || got.Version != "2026.12.02" {
		t.Errorf("a pinned version moved to %s, %v", got.Version, err)
	}
	if _, err := u.Rollback(u.Status().Current, "x"); !errors.Is(err, ErrPinned) {
		t.Errorf("rollback of a pinned version: %v", err)
	}
	for _, bad := range []string{"2026.11.30", "../../etc", "", "2026.12.09"} {
		if err := u.Pin(t.Context(), bad); err == nil {
			t.Errorf("pinned to %q", bad)
		}
	}
	if err := u.Unpin(); err != nil {
		t.Fatal(err)
	}
	mustUpdate(t, u, "2026.12.03")
	if err := u.Pin(t.Context(), floorVersion); err != nil || u.Status().Current != floorVersion {
		t.Errorf("pin to the floor: %v, %+v", err, u.Status())
	}
}

func TestStableChannelMayBeOlderThanNightlyButNotThanFloor(t *testing.T) {
	hub := newFakeGitHub(t)
	u := hub.openTest(t.TempDir(), floorVersion, "")
	for day := 5; day <= 7; day++ {
		version := fmt.Sprintf("2026.12.%02d", day)
		hub.publish(Nightly, version, fakeYtdlp(version, ""))
		mustUpdate(t, u, version)
	}
	if err := u.SetChannel("beta"); err == nil {
		t.Error("an unknown channel was accepted")
	}
	if err := u.SetChannel(Stable); err != nil {
		t.Fatal(err)
	}
	hub.latest[Stable] = "2026.11.01"
	if _, switched, err := u.Update(t.Context()); switched || err != nil {
		t.Errorf("went below the floor: %v, %v", switched, err)
	}
	hub.publish(Stable, "2026.12.02", fakeYtdlp("2026.12.02", ""))
	mustUpdate(t, u, "2026.12.02")
}

func TestOnlyOneUpdateAtATime(t *testing.T) {
	hub := newFakeGitHub(t)
	u := hub.openTest(t.TempDir(), floorVersion, "")
	if err := u.begin(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := u.Update(t.Context()); !errors.Is(err, ErrBusy) {
		t.Errorf("a second update: %v", err)
	}
	u.end()
}

func TestDamagedStateFallsBackToFloor(t *testing.T) {
	hub, dir := newFakeGitHub(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, stateFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, temporaryPrefix+"version-1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := hub.openTest(dir, floorVersion, "").Status(); got.Current != floorVersion {
		t.Errorf("status %+v", got)
	}
	if got := folders(t, dir); len(got) != 0 {
		t.Errorf("leftovers: %v", got)
	}
}

// ---- Bad releases ----

func TestTrialFailureRejectsTheVersion(t *testing.T) {
	for name, script := range map[string]string{
		"wrong version":        fakeYtdlp("2026.12.01", ""), // an old release under a new name
		"does not start":       "#!/bin/sh\nexit 1\n",
		"cannot download":      fakeYtdlp("2026.12.02", `case "$*" in *clip.mp4*) exit 1;; esac`),
		"cannot read the page": fakeYtdlp("2026.12.02", offline),
	} {
		t.Run(name, func(t *testing.T) {
			hub, dir := newFakeGitHub(t), t.TempDir()
			hub.publish(Nightly, "2026.12.02", script)
			u := hub.openTest(dir, floorVersion, "")
			got, switched, err := u.Update(t.Context())
			if err == nil || switched || got.Version != floorVersion {
				t.Fatalf("got %s, %v, %v", got.Version, switched, err)
			}
			if u.Status().Rejected["2026.12.02"] == "" || len(folders(t, dir)) != 0 {
				t.Errorf("status %+v, folders %v", u.Status(), folders(t, dir))
			}
			before := hub.fetches.Load()
			if _, _, err := u.Update(t.Context()); err != nil || hub.fetches.Load() != before {
				t.Errorf("a rejected version was fetched again: %v", err)
			}
		})
	}
}

// refuses fails the public page with yt-dlp's words for something.
func refuses(words string) string {
	return `case "$*" in *probe.test*) echo "ERROR: [youtube] 1: ` + words + `" >&2; exit 1;; esac`
}

// Where the site turns every version away, its page says nothing about the new one, which has passed
// the tests that need no internet.
func TestSharedFailureOfThePublicPage(t *testing.T) {
	const (
		bot, network = "Sign in to confirm you're not a bot", "timed out"
		busy, broken = "HTTP Error 429: Too Many Requests", "Unable to extract player"
	)
	for name, test := range map[string]struct {
		new, current string
		noClip       bool
		installed    bool
	}{
		"bot check":                       {new: bot, current: bot, installed: true},
		"network":                         {new: network, current: network, installed: true},
		"rate limit":                      {new: busy, current: busy},
		"both broken":                     {new: broken, current: broken},
		"different reasons":               {new: broken, current: bot},
		"the current fails its clip also": {new: bot, current: bot, noClip: true},
	} {
		t.Run(name, func(t *testing.T) {
			hub, current := newFakeGitHub(t), refuses(test.current)
			if test.noClip {
				current += "\n" + `case "$*" in *clip.mp4*) exit 1;; esac`
			}
			hub.publish(Nightly, "2026.12.02", fakeYtdlp("2026.12.02", refuses(test.new)))
			u := hub.openTest(t.TempDir(), floorVersion, current)
			_, switched, err := u.Update(t.Context())
			if switched != test.installed || errors.Is(err, ErrInconclusive) == test.installed {
				t.Errorf("switched %v, %v", switched, err)
			}
			if rejected := u.Status().Rejected; len(rejected) != 0 {
				t.Errorf("rejected %v", rejected)
			}
		})
	}
}

func TestCancelledUpdateRejectsNothing(t *testing.T) {
	hub, dir := newFakeGitHub(t), t.TempDir()
	hub.publish(Nightly, "2026.12.02", fakeYtdlp("2026.12.02", ""))
	u := hub.openTest(dir, floorVersion, "")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := u.Update(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
	if status := u.Status(); len(status.Rejected) != 0 || len(folders(t, dir)) != 0 {
		t.Errorf("status %+v, folders %v", status, folders(t, dir))
	}
}

func TestTamperedReleasesAreNeverRun(t *testing.T) {
	const version = "2026.12.02"
	ran := filepath.Join(t.TempDir(), "ran")
	evil := fakeYtdlp(version, "touch "+ran)
	for name, tamper := range map[string]func(hub *fakeGitHub){
		"archive": func(hub *fakeGitHub) {
			hub.files[hub.path(Nightly, version, testAsset)] = zipOf(hub.t, zipEntry{"yt-dlp_test", evil, 0o755})
		},
		"archive and checksums": func(hub *fakeGitHub) {
			path := hub.path(Nightly, version, "SHA2-256SUMS.sig")
			good := hub.files[path]
			hub.publish(Nightly, version, evil)
			hub.files[path] = good
		},
		"signed by another key": func(hub *fakeGitHub) {
			mine := hub.signer
			other, err := openpgp.NewEntity("other", "", "test@example.test", nil)
			if err != nil {
				hub.t.Fatal(err)
			}
			hub.signer = other
			hub.publish(Nightly, version, evil)
			hub.signer = mine
		},
		"no signature": func(hub *fakeGitHub) {
			delete(hub.files, hub.path(Nightly, version, "SHA2-256SUMS.sig"))
		},
		"path outside the folder": func(hub *fakeGitHub) {
			hub.publishArchive(Nightly, version, zipOf(hub.t, zipEntry{"../yt-dlp_test", evil, 0o755}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			hub, dir := newFakeGitHub(t), t.TempDir()
			hub.publish(Nightly, version, fakeYtdlp(version, ""))
			u := hub.openTest(dir, floorVersion, "")
			tamper(hub)
			if _, switched, err := u.Update(t.Context()); switched || err == nil {
				t.Errorf("the release was accepted: %v", err)
			}
			if _, err := os.Stat(ran); err == nil {
				t.Error("tampered code ran")
			}
			if got := folders(t, dir); len(got) != 0 {
				t.Errorf("leftovers: %v", got)
			}
		})
	}
}

// A site that limits an address for good is like one that always asks for a bot check. A limit that
// passes says nothing, so only one that is still there at a later day's check counts.
func TestLastingRateLimit(t *testing.T) {
	hub, busy := newFakeGitHub(t), refuses("HTTP Error 429: Too Many Requests")
	hub.publish(Nightly, "2026.12.02", fakeYtdlp("2026.12.02", busy))
	dir := t.TempDir()
	u := hub.openTest(dir, floorVersion, busy)
	for range 2 {
		if _, switched, err := u.Update(t.Context()); switched || !errors.Is(err, ErrInconclusive) {
			t.Fatalf("at first: switched %v, %v", switched, err)
		}
	}
	content, err := os.ReadFile(filepath.Join(dir, stateFile))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err := json.Unmarshal(content, &saved); err != nil {
		t.Fatal(err)
	}
	saved["limited_since"] = time.Now().Add(-23 * time.Hour)
	if content, err = json.Marshal(saved); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateFile), content, 0o600); err != nil {
		t.Fatal(err)
	}
	u = hub.openTest(dir, floorVersion, busy)
	if _, switched, err := u.Update(t.Context()); !switched || err != nil {
		t.Errorf("a day later: switched %v, %v", switched, err)
	}
	if !u.state.LimitedSince.IsZero() {
		t.Error("the note outlived the update")
	}
}
