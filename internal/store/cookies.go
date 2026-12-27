// Which sites have cookies. The cookies themselves are private files; only their paths are here.
package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Cookie is one site's cookie file.
type Cookie struct {
	Site     string
	Path     string
	LastOKAt time.Time // when they last worked; zero if they never have
}

// SaveCookie records a site's cookie file, in place of an earlier one.
func (s *Store) SaveCookie(ctx context.Context, site, path string) error {
	if _, err := s.db.ExecContext(ctx, `INSERT INTO cookie (site, path) VALUES (?, ?)
		ON CONFLICT (site) DO UPDATE SET path = excluded.path, last_ok_at = NULL`, site, path); err != nil {
		return fmt.Errorf("saving cookies for %s: %w", site, err)
	}
	return nil
}

// ListCookies returns every site that has cookies, by name.
func (s *Store) ListCookies(ctx context.Context) ([]Cookie, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT site, path, last_ok_at FROM cookie ORDER BY site")
	cookies, err := collect(rows, err, func(row scanner) (cookie Cookie, err error) {
		var worked sql.NullInt64
		err = row.Scan(&cookie.Site, &cookie.Path, &worked)
		cookie.LastOKAt = fromMillis(worked)
		return cookie, err
	})
	if err != nil {
		return nil, fmt.Errorf("listing cookies: %w", err)
	}
	return cookies, nil
}

// CookieWorked records that a site accepted its cookies just now.
func (s *Store) CookieWorked(ctx context.Context, site string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE cookie SET last_ok_at = ? WHERE site = ?", s.now().UnixMilli(), site); err != nil {
		return fmt.Errorf("recording that the cookies for %s work: %w", site, err)
	}
	return nil
}

// DeleteCookie forgets a site's cookies. Deleting the file is the caller's job.
func (s *Store) DeleteCookie(ctx context.Context, site string) error {
	if err := execOne(ctx, s.db, "DELETE FROM cookie WHERE site = ?", site); err != nil {
		return fmt.Errorf("deleting cookies for %s: %w", site, err)
	}
	return nil
}
