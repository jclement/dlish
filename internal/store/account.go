// The one local account, its sessions, and settings. Only hashes of the password and of session
// tokens are stored, so a copy of the database does not let anyone sign in.
package store

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

var (
	// ErrAccountExists means setup is over: there is only ever one account.
	ErrAccountExists = errors.New("an account already exists. Sign in instead")
	// ErrBadLogin covers a wrong name and a wrong password alike.
	ErrBadLogin = errors.New("that name and password do not match")
	// ErrNoSession means the session is unknown or has ended.
	ErrNoSession = errors.New("sign in again")
)

// ---- Account ----

// HasAccount reports whether first-run setup has happened.
func (s *Store) HasAccount(ctx context.Context) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM account)").Scan(&exists); err != nil {
		return false, fmt.Errorf("looking for the account: %w", err)
	}
	return exists, nil
}

// CreateAccount makes the account. It works once; later calls return ErrAccountExists.
func (s *Store) CreateAccount(ctx context.Context, username, password string) error {
	if strings.TrimSpace(username) == "" || password == "" {
		return errors.New("creating account: choose a name and a password")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return fmt.Errorf("creating account: %w", err)
	}
	_, err = insert(ctx, s.db, "INSERT INTO account (id, username, password_hash, updated_at) VALUES (1, ?, ?, ?)",
		username, hash, s.now().UnixMilli())
	if errors.Is(err, ErrDuplicate) {
		return ErrAccountExists
	}
	if err != nil {
		return fmt.Errorf("creating account: %w", err)
	}
	return nil
}

// Username returns the account's name, or ErrNotFound before setup.
func (s *Store) Username(ctx context.Context) (string, error) {
	var name string
	if err := translate(s.db.QueryRowContext(ctx, "SELECT username FROM account").Scan(&name)); err != nil {
		return "", fmt.Errorf("reading the account: %w", err)
	}
	return name, nil
}

// CheckLogin returns nil if the name and password are right, and ErrBadLogin if not.
func (s *Store) CheckLogin(ctx context.Context, username, password string) error {
	var storedName, hash string
	err := translate(s.db.QueryRowContext(ctx, "SELECT username, password_hash FROM account").Scan(&storedName, &hash))
	if errors.Is(err, ErrNotFound) {
		return ErrBadLogin
	}
	if err != nil {
		return fmt.Errorf("checking login: %w", err)
	}
	// Check the password even if the name is wrong, so the time taken does not reveal the name.
	passwordOK, err := checkPassword(hash, password)
	if err != nil {
		return fmt.Errorf("checking login: %w", err)
	}
	if !passwordOK || subtle.ConstantTimeCompare([]byte(storedName), []byte(username)) != 1 {
		return ErrBadLogin
	}
	return nil
}

// SetPassword changes the password and ends every session.
func (s *Store) SetPassword(ctx context.Context, password string) error {
	if password == "" {
		return errors.New("changing password: choose a password")
	}
	hash, err := hashPassword(password)
	if err != nil {
		return fmt.Errorf("changing password: %w", err)
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM session"); err != nil {
			return err
		}
		return execOne(ctx, tx, "UPDATE account SET password_hash = ?, updated_at = ?", hash, s.now().UnixMilli())
	})
	if err != nil {
		return fmt.Errorf("changing password: %w", err)
	}
	return nil
}

const (
	passwordScheme = "pbkdf2-sha256"
	// passwordRounds is OWASP's figure for PBKDF2 with SHA-256. It is stored with each hash, so
	// raising it later does not invalidate old ones.
	passwordRounds  = 600_000
	passwordKeySize = 32
	saltSize        = 16
)

func hashPassword(password string) (string, error) {
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, passwordRounds, passwordKeySize)
	if err != nil {
		return "", err
	}
	encode := base64.RawStdEncoding.EncodeToString
	return strings.Join([]string{passwordScheme, strconv.Itoa(passwordRounds), encode(salt), encode(key)}, "$"), nil
}

func checkPassword(hash, password string) (bool, error) {
	parts := strings.Split(hash, "$")
	if len(parts) != 4 || parts[0] != passwordScheme {
		return false, errors.New("the stored password hash is not in a form dlish knows")
	}
	rounds, errRounds := strconv.Atoi(parts[1])
	salt, errSalt := base64.RawStdEncoding.DecodeString(parts[2])
	want, errKey := base64.RawStdEncoding.DecodeString(parts[3])
	if err := errors.Join(errRounds, errSalt, errKey); err != nil {
		return false, fmt.Errorf("reading the stored password hash: %w", err)
	}
	got, err := pbkdf2.Key(sha256.New, password, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1, err
}

// ---- Sessions ----

// CreateSession starts a session and returns its token, which exists only in this return value.
func (s *Store) CreateSession(ctx context.Context, lifetime time.Duration) (token string, err error) {
	token, now := rand.Text(), s.now()
	if _, err := s.db.ExecContext(ctx, "DELETE FROM session WHERE expires_at <= ?", now.UnixMilli()); err != nil {
		return "", fmt.Errorf("clearing old sessions: %w", err)
	}
	if _, err := insert(ctx, s.db, "INSERT INTO session (token_hash, created_at, expires_at) VALUES (?, ?, ?)",
		hashToken(token), now.UnixMilli(), now.Add(lifetime).UnixMilli()); err != nil {
		return "", fmt.Errorf("creating session: %w", err)
	}
	return token, nil
}

// CheckSession returns nil for a current session and ErrNoSession otherwise.
func (s *Store) CheckSession(ctx context.Context, token string) error {
	var current bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM session WHERE token_hash = ? AND expires_at > ?)",
		hashToken(token), s.now().UnixMilli()).Scan(&current); err != nil {
		return fmt.Errorf("checking session: %w", err)
	}
	if !current {
		return ErrNoSession
	}
	return nil
}

// DeleteSession signs one session out. An unknown token is not an error.
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	if _, err := s.db.ExecContext(ctx, "DELETE FROM session WHERE token_hash = ?", hashToken(token)); err != nil {
		return fmt.Errorf("deleting session: %w", err)
	}
	return nil
}

// hashToken needs no salt or stretching: a token has 128 random bits and cannot be guessed.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// ---- Settings ----

// GetSetting returns a setting, or fallback if it was never set.
func (s *Store) GetSetting(ctx context.Context, name, fallback string) (string, error) {
	var value string
	err := translate(s.db.QueryRowContext(ctx, "SELECT value FROM setting WHERE name = ?", name).Scan(&value))
	if errors.Is(err, ErrNotFound) {
		return fallback, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading setting %s: %w", name, err)
	}
	return value, nil
}

// SetSetting saves a setting. Errors name the setting but never its value, which may be a secret.
func (s *Store) SetSetting(ctx context.Context, name, value string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO setting (name, value) VALUES (?, ?)
		ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, value); err != nil {
		return fmt.Errorf("saving setting %s: %w", name, err)
	}
	return nil
}
