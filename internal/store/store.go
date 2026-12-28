// Package store keeps dlish's state in SQLite. All SQL lives here; nothing else touches the
// database. Rules that protect someone's archive, such as one row per video for ever and one
// running job per site, are constraints in the schema and not only checks in this code.
package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("something with this name or path already exists")
	ErrInUse     = errors.New("still in use")
)

// Store is the database. It is safe for concurrent use.
type Store struct {
	db  *sql.DB
	now func() time.Time // replaced in tests
}

// Open opens or creates the database at path and brings its schema up to date. A new database is
// given starting profiles, rules and libraries under mediaDir; creating the library folders
// themselves is the caller's job.
func Open(ctx context.Context, path, mediaDir string) (*Store, error) {
	// Create the file first so that it is private. It holds password and session hashes, and
	// SQLite gives its -wal and -shm files the same permissions.
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("creating database: %w", err)
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("creating database: %w", err)
	}
	db, err := sql.Open("sqlite", dataSource(path))
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	s := &Store{db: db, now: time.Now}
	if err := s.migrate(ctx, path, mediaDir); err != nil {
		return nil, errors.Join(err, db.Close())
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func dataSource(path string) string {
	options := url.Values{
		"_pragma": {
			"busy_timeout(10000)",
			"journal_mode(WAL)",
			"foreign_keys(1)",
			// FULL, because the filing journal must survive a power cut once written. NORMAL can
			// lose the latest commits in WAL mode.
			"synchronous(FULL)",
		},
		// Take the write lock when a transaction begins. Otherwise two that read and then write
		// can both read, and one fails with a busy error that waiting cannot solve.
		"_txlock": {"immediate"},
	}
	return "file:" + (&url.URL{Path: path}).EscapedPath() + "?" + options.Encode()
}

// ---- Migrations ----

//go:embed migrations/*.sql
var migrationFiles embed.FS

// migrate runs each numbered file once, in order. SQLite's user_version records the last one.
func (s *Store) migrate(ctx context.Context, path, mediaDir string) error {
	names, err := fs.Glob(migrationFiles, "migrations/*.sql") // sorted
	if err != nil {
		return fmt.Errorf("listing migrations: %w", err)
	}
	return s.inTx(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return fmt.Errorf("reading schema version: %w", err)
		}
		if version > len(names) {
			return fmt.Errorf("the database is from a newer dlish (schema %d, this one knows %d). Run that version, or restore %s", version, len(names), restoreCopy(ctx, path, len(names)))
		}
		if version > 0 && version < len(names) {
			if err := s.backup(ctx, path, version); err != nil {
				return fmt.Errorf("could not back up %s before updating it. Check free space and folder permissions, then restart dlish: %w", path, err)
			}
		}
		for number, name := range names[version:] {
			script, err := migrationFiles.ReadFile(name)
			if err != nil {
				return fmt.Errorf("reading %s: %w", name, err)
			}
			if _, err := tx.ExecContext(ctx, string(script)); err != nil {
				return fmt.Errorf("applying %s: %w", name, err)
			}
			if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version+number+1)); err != nil {
				return fmt.Errorf("recording schema version: %w", err)
			}
		}
		if version == 0 {
			return seed(ctx, tx, mediaDir)
		}
		return nil
	})
}

// ---- Helpers ----

// querier is a database or a transaction.
type querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// inTx runs fn in one write transaction: all of it happens, or none.
func (s *Store) inTx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	if err := fn(tx); err != nil {
		if rollback := tx.Rollback(); rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			return errors.Join(err, rollback)
		}
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing: %w", err)
	}
	return nil
}

// translate turns SQLite's constraint errors into ones callers can test for.
func translate(err error) error {
	var failure *sqlite.Error
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if !errors.As(err, &failure) {
		return err
	}
	switch failure.Code() {
	case sqlite3.SQLITE_CONSTRAINT_UNIQUE, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY:
		return errors.Join(ErrDuplicate, err)
	case sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY:
		return errors.Join(ErrInUse, err)
	}
	return err
}

// execOne runs a statement that must change exactly one row.
func execOne(ctx context.Context, q querier, query string, args ...any) error {
	result, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return translate(err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if changed == 0 {
		return ErrNotFound
	}
	return nil
}

func insert(ctx context.Context, q querier, query string, args ...any) (int64, error) {
	result, err := q.ExecContext(ctx, query, args...)
	if err != nil {
		return 0, translate(err)
	}
	return result.LastInsertId()
}

type scanner interface{ Scan(dest ...any) error }

// collect reads every row with scan.
func collect[T any](rows *sql.Rows, err error, scan func(scanner) (T, error)) ([]T, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var all []T
	for rows.Next() {
		value, err := scan(rows)
		if err != nil {
			return nil, err
		}
		all = append(all, value)
	}
	return all, rows.Err()
}

func toJSON(value any) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("encoding %T: %w", value, err)
	}
	return string(encoded), nil
}

// millis stores a time. The zero time becomes NULL.
func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func fromMillis(value sql.NullInt64) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return time.UnixMilli(value.Int64).UTC()
}

// nullID stores an optional reference. Zero becomes NULL.
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}
