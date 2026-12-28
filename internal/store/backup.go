package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const backupDate = "2006-01-02T150405.000000000Z"

// The migration transaction holds the write lock. VACUUM needs a separate
// connection, which can still read every committed page, including the WAL.
func (s *Store) backup(ctx context.Context, path string, version int) (err error) {
	tmp := path + ".backup.tmp"
	if err := clearPartial(tmp); err != nil {
		return err
	}
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	published := false
	defer func() {
		_ = f.Close()
		if !published {
			err = errors.Join(err, clearPartial(tmp))
		}
	}()
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", tmp); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := checkCopy(ctx, tmp, version); err != nil {
		return err
	}
	sum, err := checksum(f)
	if err != nil {
		return err
	}
	name := fmt.Sprintf("%s.v%d-%s-%s.bak", path, version, s.now().UTC().Format(backupDate), sum)
	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		return fmt.Errorf("cannot safely create %s", name)
	}
	if err := os.Rename(tmp, name); err != nil {
		return err
	}
	published = true
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	if err := errors.Join(folderSyncError(dir.Sync()), dir.Close()); err != nil {
		return err
	}
	slog.Info("Saved the database before updating it", "path", name)
	pruneCopies(path, name)
	return nil
}

// A killed VACUUM can also leave a rollback journal. These names are reserved
// for the unfinished copy. Never follow a link or remove a directory.
func clearPartial(tmp string) error {
	var partial []string
	for _, name := range []string{tmp, tmp + "-journal", tmp + "-wal", tmp + "-shm"} {
		info, err := os.Lstat(name)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("move %s aside before trying again", name)
		}
		partial = append(partial, name)
	}
	// Remove the main file last so an interruption still leaves a recognizable set.
	for _, name := range slices.Backward(partial) {
		if err := os.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

func checkCopy(ctx context.Context, path string, version int) error {
	// This file stands alone. Checking it must not create a WAL or read a stray one.
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("backup failed its integrity check: %s", result)
	}
	var got int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&got); err != nil {
		return err
	}
	if got != version {
		return fmt.Errorf("backup has schema %d, expected %d", got, version)
	}
	return nil
}

// Keep a fingerprint in the name so a copy someone has since changed stays.
func checksum(f *os.File) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)[:16]), nil
}

type savedCopy struct {
	path, date, sum string
	version         int
}

var copySuffix = regexp.MustCompile(`^\.v([1-9][0-9]*)-([0-9-]+T[0-9]{6}\.[0-9]{9}Z)-([0-9a-f]{32})\.bak$`)

func savedCopies(path string) []savedCopy {
	dir, base := filepath.Dir(path), filepath.Base(path)
	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.Warn("Could not list database backups", "error", err)
		return nil
	}
	var copies []savedCopy
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), base)
		if !ok || !entry.Type().IsRegular() {
			continue
		}
		match := copySuffix.FindStringSubmatch(suffix)
		if match == nil {
			continue
		}
		if _, err := time.Parse(backupDate, match[2]); err != nil {
			continue
		}
		version, err := strconv.Atoi(match[1])
		if err != nil {
			continue
		}
		copies = append(copies, savedCopy{filepath.Join(dir, entry.Name()), match[2], match[3], version})
	}
	slices.SortFunc(copies, func(a, b savedCopy) int { return strings.Compare(b.date, a.date) })
	return copies
}

func (c savedCopy) unchanged() bool {
	f, err := os.Open(c.path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	sum, err := checksum(f)
	return err == nil && sum == c.sum
}

func pruneCopies(path, latest string) {
	kept := 1
	for _, c := range savedCopies(path) {
		if c.path == filepath.Clean(latest) || !c.unchanged() {
			continue
		}
		if kept < 3 {
			kept++
			continue
		}
		if err := os.Remove(c.path); err != nil {
			slog.Warn("Could not remove an old database backup", "error", err)
		}
	}
}

func restoreCopy(ctx context.Context, path string, maxVersion int) string {
	for _, c := range savedCopies(path) {
		if c.version <= maxVersion && c.unchanged() && checkCopy(ctx, c.path, c.version) == nil {
			return c.path
		}
	}
	return "a compatible backup"
}

// Some filesystems can sync a file but do not support syncing a directory.
func folderSyncError(err error) error {
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOTSUP) ||
		errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.ENOSYS) {
		return nil
	}
	return err
}
