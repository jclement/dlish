package updater

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Limits on an archive. Today's have about 175 files and 140 MB.
const (
	maxArchiveFiles = 5_000
	maxUnpackedSize = 1 << 30
)

// unpack extracts a zip into dest, an existing empty folder. The archive is signed, so this guards
// against mistakes more than malice: anything but plain files and folders is refused, and os.Root
// keeps every write inside dest.
func unpack(archive, dest string) error {
	reader, err := zip.OpenReader(archive)
	if err != nil {
		return fmt.Errorf("opening the archive: %w", err)
	}
	defer func() { _ = reader.Close() }()
	if len(reader.File) > maxArchiveFiles {
		return fmt.Errorf("the archive has %d files, which is too many", len(reader.File))
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return fmt.Errorf("opening the version folder: %w", err)
	}
	defer func() { _ = root.Close() }()

	remaining := int64(maxUnpackedSize)
	for _, file := range reader.File {
		written, err := unpackOne(root, file, remaining)
		if err != nil {
			return fmt.Errorf("unpacking %q: %w", file.Name, err)
		}
		remaining -= written
	}
	return nil
}

func unpackOne(root *os.Root, file *zip.File, remaining int64) (int64, error) {
	name := strings.TrimSuffix(file.Name, "/")
	if strings.Contains(name, `\`) || !filepath.IsLocal(name) {
		return 0, errors.New("the path leads outside the archive")
	}
	mode := file.Mode()
	if mode.IsDir() {
		return 0, root.MkdirAll(name, 0o755)
	}
	if !mode.IsRegular() {
		return 0, errors.New("only plain files are allowed")
	}
	if err := root.MkdirAll(path.Dir(name), 0o755); err != nil {
		return 0, err
	}
	permissions := os.FileMode(0o644)
	if mode&0o111 != 0 {
		permissions = 0o755
	}
	source, err := file.Open()
	if err != nil {
		return 0, err
	}
	defer func() { _ = source.Close() }()
	target, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, permissions)
	if err != nil {
		return 0, err
	}
	// Count what comes out rather than trust the size in the header.
	written, err := io.Copy(target, io.LimitReader(source, remaining+1))
	err = errors.Join(err, target.Close())
	if err == nil && written > remaining {
		err = errors.New("the archive is too large")
	}
	return written, err
}
