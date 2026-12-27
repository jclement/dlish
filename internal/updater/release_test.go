package updater

import (
	"os"
	"path/filepath"
	"testing"
)

// testdata holds the checksums and signature of nightly 2026.12.22.232701, as published.
func TestEmbeddedKeyVerifiesARealRelease(t *testing.T) {
	keys, err := newVerifier(signingKey, signingFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile("testdata/SHA2-256SUMS")
	if err != nil {
		t.Fatal(err)
	}
	signature, err := os.ReadFile("testdata/SHA2-256SUMS.sig")
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.verify(sums, signature); err != nil {
		t.Errorf("a genuine release was refused: %v", err)
	}
	for _, asset := range []string{"yt-dlp_linux.zip", "yt-dlp_musllinux_aarch64.zip", "yt-dlp_macos.zip"} {
		if _, err := checksumFor(sums, asset); err != nil {
			t.Error(err)
		}
	}
	sums[0] ^= 1
	if err := keys.verify(sums, signature); err == nil {
		t.Error("altered checksums were accepted")
	}
	if _, err := newVerifier(signingKey, "00"+signingFingerprint[2:]); err == nil {
		t.Error("a key with another fingerprint was accepted")
	}
}

func TestChecksumForMatchesWholeNames(t *testing.T) {
	const zeros = "0000000000000000000000000000000000000000000000000000000000000000"
	sums := []byte(zeros + "  yt-dlp_linux.zip.old\n" + zeros + " *yt-dlp_macos.zip\nabc  short\n")
	if _, err := checksumFor(sums, "yt-dlp_macos.zip"); err != nil {
		t.Error(err)
	}
	for _, name := range []string{"yt-dlp_linux.zip", "linux.zip", "short"} {
		if _, err := checksumFor(sums, name); err == nil {
			t.Errorf("found a checksum for %q", name)
		}
	}
}

func TestCompareVersions(t *testing.T) {
	ordered := []string{"2025.12.31", "2026.2.1", "2026.12.12", "2026.12.12.1", "2026.12.12.230000", "2026.12.13"}
	for i := range ordered {
		for j := range ordered {
			got := compareVersions(ordered[i], ordered[j])
			if (got < 0) != (i < j) || (got > 0) != (i > j) {
				t.Errorf("compare(%s, %s) = %d", ordered[i], ordered[j], got)
			}
		}
	}
}

func TestAssetName(t *testing.T) {
	for _, test := range []struct {
		system, architecture string
		musl                 bool
		want                 string
	}{
		{"linux", "amd64", false, "yt-dlp_linux.zip"}, {"linux", "arm64", false, "yt-dlp_linux_aarch64.zip"},
		{"linux", "amd64", true, "yt-dlp_musllinux.zip"}, {"linux", "arm64", true, "yt-dlp_musllinux_aarch64.zip"},
		{"darwin", "arm64", false, "yt-dlp_macos.zip"}, {"linux", "riscv64", false, ""}, {"windows", "amd64", false, ""},
	} {
		got, err := assetName(test.system, test.architecture, test.musl)
		if got != test.want || (err == nil) != (test.want != "") {
			t.Errorf("%+v: got %q, %v", test, got, err)
		}
	}
}

func TestUnpack(t *testing.T) {
	unpackInto := func(t *testing.T, entries ...zipEntry) (string, error) {
		t.Helper()
		parent := t.TempDir()
		dest, archive := filepath.Join(parent, "dest"), filepath.Join(parent, "a.zip")
		if err := os.Mkdir(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(archive, zipOf(t, entries...), 0o600); err != nil {
			t.Fatal(err)
		}
		return dest, unpack(archive, dest)
	}

	dest, err := unpackInto(t, zipEntry{"_internal/", "", os.ModeDir | 0o755},
		zipEntry{"_internal/deep/lib", "lib", 0o600}, zipEntry{"yt-dlp", "bin", os.ModeSetuid | 0o777})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{"_internal/deep/lib": 0o644, "yt-dlp": 0o755} {
		if stat, err := os.Stat(filepath.Join(dest, name)); err != nil || stat.Mode() != want {
			t.Errorf("%s: %v, %v; want mode %s", name, stat, err, want)
		}
	}

	for name, entry := range map[string]zipEntry{
		"parent":    {"../escaped", "x", 0o644},
		"nested":    {"a/../../escaped", "x", 0o644},
		"absolute":  {"/tmp/escaped", "x", 0o644},
		"backslash": {`..\escaped`, "x", 0o644},
		"symlink":   {"link", "/etc/passwd", os.ModeSymlink | 0o777},
	} {
		dest, err := unpackInto(t, entry)
		if err == nil {
			t.Errorf("%s: unpacked", name)
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(dest), "escaped")); err == nil {
			t.Errorf("%s: escaped the folder", name)
		}
	}
	if _, err := unpackInto(t, zipEntry{"same", "1", 0o644}, zipEntry{"same", "2", 0o644}); err == nil {
		t.Error("a repeated name was accepted")
	}
}
