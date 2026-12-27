package updater

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// Channel is a stream of yt-dlp releases.
type Channel string

const (
	Nightly Channel = "nightly"
	Stable  Channel = "stable"
)

// repositories are where yt-dlp publishes each channel.
var repositories = map[Channel]string{
	Nightly: "yt-dlp/yt-dlp-nightly-builds",
	Stable:  "yt-dlp/yt-dlp",
}

const (
	githubURL      = "https://github.com"
	maxSumsSize    = 1 << 20
	maxArchiveSize = 300 << 20
)

// ---- Versions ----

// versionPattern also keeps a release name safe to use as a folder name.
var versionPattern = regexp.MustCompile(`^\d{4}\.\d{1,2}\.\d{1,2}(\.\d{1,6})?$`)

// compareVersions orders yt-dlp's date versions; "2026.12.12" comes before "2026.12.12.1".
func compareVersions(a, b string) int {
	left, right := strings.Split(a, "."), strings.Split(b, ".")
	for i := range max(len(left), len(right)) {
		if difference := versionPart(left, i) - versionPart(right, i); difference != 0 {
			return difference
		}
	}
	return 0
}

func versionPart(parts []string, i int) int {
	if i >= len(parts) {
		return -1
	}
	number, _ := strconv.Atoi(parts[i])
	return number
}

// ---- Releases ----

// releases reads one channel's releases from GitHub. It uses the plain web addresses, because the
// API allows only 60 requests an hour from one address.
type releases struct {
	client  *http.Client
	baseURL string
	asset   string // archive for this machine
	keys    verifier
}

// latest reads the version from the redirect of the "latest release" page.
func (r releases) latest(ctx context.Context, channel Channel) (string, error) {
	address := r.baseURL + "/" + repositories[channel] + "/releases/latest"
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, address, nil)
	if err != nil {
		return "", fmt.Errorf("looking for a new yt-dlp: %w", err)
	}
	client := *r.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("looking for a new yt-dlp: %w", err)
	}
	_ = res.Body.Close()
	target, err := res.Location()
	if err != nil {
		return "", fmt.Errorf("looking for a new yt-dlp: GitHub answered %s", res.Status)
	}
	version := path.Base(target.Path)
	if !versionPattern.MatchString(version) {
		return "", fmt.Errorf("looking for a new yt-dlp: %q is not a version", version)
	}
	return version, nil
}

// fetch downloads and verifies a release and unpacks it into dir, an existing empty folder.
func (r releases) fetch(ctx context.Context, channel Channel, version, dir string) error {
	base := r.baseURL + "/" + repositories[channel] + "/releases/download/" + version + "/"
	var sums, signature bytes.Buffer
	if err := r.get(ctx, base+"SHA2-256SUMS", &sums, maxSumsSize); err != nil {
		return err
	}
	if err := r.get(ctx, base+"SHA2-256SUMS.sig", &signature, maxSumsSize); err != nil {
		return err
	}
	// The checksums mean nothing until the signature is good.
	if err := r.keys.verify(sums.Bytes(), signature.Bytes()); err != nil {
		return err
	}
	want, err := checksumFor(sums.Bytes(), r.asset)
	if err != nil {
		return err
	}

	archive, err := os.CreateTemp(filepath.Dir(dir), temporaryPrefix+"archive-")
	if err != nil {
		return fmt.Errorf("creating a file for the download: %w", err)
	}
	defer func() { _ = os.Remove(archive.Name()) }()
	hash := sha256.New()
	err = r.get(ctx, base+r.asset, io.MultiWriter(archive, hash), maxArchiveSize)
	if err = errors.Join(err, archive.Close()); err != nil {
		return err
	}
	if !bytes.Equal(hash.Sum(nil), want) {
		return fmt.Errorf("%s does not match its signed checksum", r.asset)
	}
	return unpack(archive.Name(), dir)
}

// get copies a file to out and fails if it is larger than limit.
func (r releases) get(ctx context.Context, address string, out io.Writer, limit int64) error {
	name := path.Base(address)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	res, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading %s: the server answered %s", name, res.Status)
	}
	written, err := io.Copy(out, io.LimitReader(res.Body, limit+1))
	if err != nil {
		return fmt.Errorf("downloading %s: %w", name, err)
	}
	if written > limit {
		return fmt.Errorf("downloading %s: it is larger than expected", name)
	}
	return nil
}

// ---- This machine ----

// assetForThisMachine names the archive to download. The folder builds are used, not the
// single-file ones, which unpack themselves to a temporary folder on every start.
func assetForThisMachine() (string, error) {
	musl, _ := filepath.Glob("/lib/ld-musl-*")
	return assetName(runtime.GOOS, runtime.GOARCH, len(musl) > 0)
}

func assetName(system, architecture string, musl bool) (string, error) {
	if system == "darwin" {
		return "yt-dlp_macos.zip", nil
	}
	suffix, known := map[string]string{"amd64": "", "arm64": "_aarch64"}[architecture]
	if system != "linux" || !known {
		return "", fmt.Errorf("yt-dlp has no build for %s on %s", system, architecture)
	}
	if musl {
		return "yt-dlp_musllinux" + suffix + ".zip", nil
	}
	return "yt-dlp_linux" + suffix + ".zip", nil
}
