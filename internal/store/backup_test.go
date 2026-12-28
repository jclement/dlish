package store

import (
	"bytes"
	"database/sql"
	"log/slog"
	"net/url"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func oldDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	schema, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	must(t, err)
	db, err := sql.Open("sqlite", dataSource(path))
	must(t, err)
	_, err = db.Exec(string(schema) + step1)
	must(t, err)
	return db
}

func backupFiles(t *testing.T, path string) []string {
	t.Helper()
	paths, err := filepath.Glob(path + ".v*.bak")
	must(t, err)
	return paths
}

func TestBackupFromWAL(t *testing.T) {
	if path := os.Getenv("DLISH_TEST_WAL"); path != "" {
		oldDatabase(t, path)
		os.Exit(0) // leave committed pages in the WAL
	}
	path := filepath.Join(t.TempDir(), "a ?#%", "dlish.db")
	must(t, os.Mkdir(filepath.Dir(path), 0700))
	cmd := osexec.Command(os.Args[0], "-test.run=^TestBackupFromWAL$")
	cmd.Env = append(os.Environ(), "DLISH_TEST_WAL="+path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if info, err := os.Stat(path + "-wal"); err != nil || info.Size() == 0 {
		t.Fatal("missing WAL", err)
	}
	tmp := path + ".backup.tmp"
	must(t, os.WriteFile(tmp, []byte("partial"), 0600))
	must(t, os.WriteFile(tmp+"-journal", []byte("unfinished"), 0600))
	// Some shares report the same permissions for every file.
	must(t, os.Chmod(tmp, 0755))
	must(t, os.Chmod(tmp+"-journal", 0755))
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(old)
	s, err := Open(t.Context(), path, "/media")
	must(t, err)
	_, err = s.db.Exec("PRAGMA user_version=999")
	must(t, err)
	must(t, s.Close())
	copies := backupFiles(t, path)
	if len(copies) != 1 || !strings.HasPrefix(copies[0], path+".v1-") {
		t.Fatalf("copies %v", copies)
	}
	copyPath := copies[0]
	if !strings.Contains(log.String(), copyPath) {
		t.Errorf("log %s", log.String())
	}
	for _, name := range []string{tmp, tmp + "-journal"} {
		if _, err := os.Lstat(name); !os.IsNotExist(err) {
			t.Errorf("%s remains", name)
		}
	}
	info, err := os.Stat(copyPath)
	must(t, err)
	if info.Mode().Perm() != 0600 {
		t.Errorf("permissions %v", info.Mode())
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: copyPath}).EscapedPath()+"?mode=ro")
	must(t, err)
	for query, want := range map[string]string{"PRAGMA integrity_check": "ok", "PRAGMA user_version": "1", "SELECT count(*) FROM item": "3"} {
		var got string
		must(t, db.QueryRow(query).Scan(&got))
		if got != want {
			t.Errorf("%s: got %s", query, got)
		}
	}
	must(t, db.Close())
	if _, err := Open(t.Context(), path, "/media"); err == nil || !strings.Contains(err.Error(), copyPath) {
		t.Fatalf("restore advice: %v", err)
	}
}

func TestBackupFailureStopsMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	must(t, oldDatabase(t, path).Close())
	tmp := path + ".backup.tmp"
	must(t, os.Mkdir(tmp, 0700))
	must(t, os.WriteFile(tmp+"-journal", []byte("mine"), 0600))
	s, err := Open(t.Context(), path, "/media")
	if err == nil {
		must(t, s.Close())
		t.Fatal("migrated without a backup")
	}
	if !strings.Contains(err.Error(), "free space") || !strings.Contains(err.Error(), "permissions") {
		t.Error(err)
	}
	db, err := sql.Open("sqlite", path)
	must(t, err)
	var version int
	must(t, db.QueryRow("PRAGMA user_version").Scan(&version))
	must(t, db.Close())
	if version != 1 || len(backupFiles(t, path)) != 0 {
		t.Fatalf("schema %d", version)
	}
	if data, err := os.ReadFile(tmp + "-journal"); err != nil || string(data) != "mine" {
		t.Fatal("removed an unrelated file")
	}
	must(t, os.Remove(tmp+"-journal"))
	must(t, os.Remove(tmp))
	s, err = Open(t.Context(), path, "/media")
	must(t, err)
	must(t, s.Close())
	if len(backupFiles(t, path)) != 1 {
		t.Fatal("no backup after retry")
	}
}

func TestBackupOnlyOnUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	for range 2 {
		s, err := Open(t.Context(), path, "/media")
		must(t, err)
		must(t, s.Close())
	}
	if copies := backupFiles(t, path); len(copies) != 0 {
		t.Fatalf("copies %v", copies)
	}
}

func TestBackupRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	upgrade := func() {
		must(t, oldDatabase(t, path).Close())
		s, err := Open(t.Context(), path, "/media")
		must(t, err)
		must(t, s.Close())
		must(t, os.Remove(path))
	}
	for range 3 {
		upgrade()
	}
	copies := backupFiles(t, path)
	if len(copies) != 3 {
		t.Fatalf("copies %v", copies)
	}
	changed := copies[0]
	must(t, os.WriteFile(changed, []byte("mine"), 0600))
	other := []string{
		changed, changed + ".save",
		strings.Replace(changed, ".v1-", ".v01-", 1),
		strings.Replace(changed, "dlish.db", "another.db", 1),
		path + ".backup.tmp.old",
	}
	for _, name := range other[1:] {
		must(t, os.WriteFile(name, []byte("mine"), 0600))
	}
	upgrade()
	upgrade()
	if _, err := os.Stat(copies[1]); !os.IsNotExist(err) {
		t.Error("oldest unchanged copy remains")
	}
	if _, err := os.Stat(copies[2]); err != nil {
		t.Error("lost a recent copy")
	}
	for _, name := range other {
		data, err := os.ReadFile(name)
		if err != nil || string(data) != "mine" {
			t.Errorf("changed %s", name)
		}
	}
}

func TestBackupRejectsBadData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	db := oldDatabase(t, path)
	// Make the table disagree with its rows in a way VACUUM does not repair.
	_, err := db.Exec(`CREATE TABLE broken (n INTEGER);
 INSERT INTO broken VALUES (NULL);
 PRAGMA writable_schema=ON;
 UPDATE sqlite_schema SET sql='CREATE TABLE broken (n INTEGER NOT NULL)' WHERE name='broken';
 PRAGMA writable_schema=OFF;`)
	must(t, err)
	must(t, db.Close())
	s, err := Open(t.Context(), path, "/media")
	if err == nil {
		must(t, s.Close())
		t.Fatal("accepted a broken database")
	}
	if !strings.Contains(err.Error(), "integrity check") || len(backupFiles(t, path)) != 0 {
		t.Fatalf("bad backup: %v", err)
	}
	if _, err := os.Lstat(path + ".backup.tmp"); !os.IsNotExist(err) {
		t.Error("failed attempt left a partial copy")
	}
}

func TestBackupRejectsWrongVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	db := oldDatabase(t, path)
	defer func() { must(t, db.Close()) }()
	s := Store{db: db, now: time.Now}
	if err := s.backup(t.Context(), path, 2); err == nil || !strings.Contains(err.Error(), "schema 1") || len(backupFiles(t, path)) != 0 {
		t.Fatalf("wrong schema: %v", err)
	}
}

func TestBackupFolderSync(t *testing.T) {
	for _, code := range []syscall.Errno{syscall.EINVAL, syscall.ENOTSUP, syscall.EOPNOTSUPP, syscall.ENOSYS} {
		err := &os.PathError{Op: "sync", Path: "config", Err: code}
		if got := folderSyncError(err); got != nil {
			t.Errorf("unsupported folder sync: %v", got)
		}
	}
	for _, code := range []syscall.Errno{syscall.EIO, syscall.ENOSPC, syscall.EACCES} {
		err := &os.PathError{Op: "sync", Path: "config", Err: code}
		if got := folderSyncError(err); got != err {
			t.Errorf("got %v, want %v", got, err)
		}
	}
}

func TestBackupLeavesLink(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dlish.db")
	tmp := path + ".backup.tmp"
	must(t, os.Symlink(path, tmp))
	if err := clearPartial(tmp); err == nil {
		t.Error("accepted a link")
	}
	if target, err := os.Readlink(tmp); err != nil || target != path {
		t.Fatal("changed the link")
	}
}

func TestBackupClearsLeftoverJournal(t *testing.T) {
	tmp := filepath.Join(t.TempDir(), "dlish.db.backup.tmp")
	must(t, os.WriteFile(tmp+"-journal", []byte("partial"), 0755))
	must(t, clearPartial(tmp))
	if _, err := os.Lstat(tmp + "-journal"); !os.IsNotExist(err) {
		t.Error("leftover journal remains")
	}
}
