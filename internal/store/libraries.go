// Libraries, quality profiles and rules: what someone sets up, and the starting set.
//
// Callers validate templates (filing), rules (routing) and extra arguments (ytdlp) first. This
// package may import only model, and guards just what the database can.
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/jclement/dlish/internal/model"
)

var (
	// ErrDefaultLibrary means the default library cannot be deleted, so everything has a home.
	ErrDefaultLibrary = errors.New("the default library cannot be deleted. Make another library the default first")
	// ErrStale means the list changed since the caller read it.
	ErrStale = errors.New("the list changed in the meantime. Reload it and try again")
)

// seed fills a new database, inside the transaction that creates it.
func seed(ctx context.Context, tx *sql.Tx, mediaDir string) error {
	profiles := []model.Profile{
		{Name: "Best quality", SubLangs: []string{"en"}},
		{Name: "Up to 1080p", MaxHeight: 1080, SubLangs: []string{"en"}},
		{Name: "Audio only", AudioOnly: true},
	}
	for i := range profiles {
		id, err := insertProfile(ctx, tx, profiles[i])
		if err != nil {
			return fmt.Errorf("adding starting profile: %w", err)
		}
		profiles[i].ID = id
	}
	best, audio := profiles[0].ID, profiles[2].ID
	libraries := []model.Library{
		{Name: "Shows", Path: filepath.Join(mediaDir, "shows"), Layout: model.LayoutShow, ProfileID: best},
		{Name: "Videos", Path: filepath.Join(mediaDir, "videos"), Layout: model.LayoutVideo, ProfileID: best, IsDefault: true},
		{Name: "Music", Path: filepath.Join(mediaDir, "music"), Layout: model.LayoutMusic, ProfileID: audio},
	}
	for i := range libraries {
		id, err := insertLibrary(ctx, tx, libraries[i])
		if err != nil {
			return fmt.Errorf("adding starting library: %w", err)
		}
		libraries[i].ID = id
	}
	rules := []model.Rule{
		{LibraryID: libraries[2].ID, Match: model.Match{Kinds: []model.Kind{model.KindAudio}}},
		{LibraryID: libraries[0].ID, Match: model.Match{Sources: []model.Source{model.SourceChannel, model.SourcePlaylist}}},
	}
	for _, rule := range rules {
		if _, err := insertRule(ctx, tx, rule); err != nil {
			return fmt.Errorf("adding starting rule: %w", err)
		}
	}
	return nil
}

// ---- Libraries ----

const libraryColumns = "id, name, path, layout, template, profile_id, jellyfin_path, is_default"

func scanLibrary(row scanner) (library model.Library, err error) {
	err = row.Scan(&library.ID, &library.Name, &library.Path, &library.Layout, &library.Template, &library.ProfileID,
		&library.JellyfinPath, &library.IsDefault)
	return library, translate(err)
}

// ListLibraries returns every library by name.
func (s *Store) ListLibraries(ctx context.Context) ([]model.Library, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+libraryColumns+" FROM library ORDER BY name")
	libraries, err := collect(rows, err, scanLibrary)
	if err != nil {
		return nil, fmt.Errorf("listing libraries: %w", err)
	}
	return libraries, nil
}

// GetLibrary returns one library.
func (s *Store) GetLibrary(ctx context.Context, id int64) (model.Library, error) {
	library, err := scanLibrary(s.db.QueryRowContext(ctx, "SELECT "+libraryColumns+" FROM library WHERE id = ?", id))
	if err != nil {
		return library, fmt.Errorf("reading library %d: %w", id, err)
	}
	return library, nil
}

// CreateLibrary adds a library and returns it with its ID. It never becomes the default here; use
// SetDefaultLibrary.
func (s *Store) CreateLibrary(ctx context.Context, library model.Library) (model.Library, error) {
	library.IsDefault = false
	id, err := insertLibrary(ctx, s.db, library)
	if err != nil {
		return library, fmt.Errorf("creating library %q: %w", library.Name, err)
	}
	library.ID = id
	return library, nil
}

func insertLibrary(ctx context.Context, q querier, library model.Library) (int64, error) {
	if err := checkLibraryPath(library.Path); err != nil {
		return 0, err
	}
	return insert(ctx, q, `INSERT INTO library (name, path, layout, template, profile_id, jellyfin_path, is_default)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, library.Name, library.Path, library.Layout, library.Template, library.ProfileID,
		library.JellyfinPath, library.IsDefault)
}

func checkLibraryPath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("library path %q must be a full path without . or .. in it", path)
	}
	return nil
}

// UpdateLibrary saves everything except whether the library is the default. Existing files are
// not moved.
func (s *Store) UpdateLibrary(ctx context.Context, library model.Library) error {
	err := checkLibraryPath(library.Path)
	if err == nil {
		err = execOne(ctx, s.db, `UPDATE library SET name = ?, path = ?, layout = ?, template = ?, profile_id = ?, jellyfin_path = ?
			WHERE id = ? AND (path=? OR NOT EXISTS(SELECT 1 FROM refile WHERE source=library.id OR target=library.id))`, library.Name, library.Path, library.Layout, library.Template, library.ProfileID, library.JellyfinPath, library.ID, library.Path)
	}
	if err != nil {
		return fmt.Errorf("updating library %q: %w", library.Name, err)
	}
	return nil
}

// SetDefaultLibrary makes one library the default in place of the current one.
func (s *Store) SetDefaultLibrary(ctx context.Context, id int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE library SET is_default = 0 WHERE is_default = 1"); err != nil {
			return err
		}
		return execOne(ctx, tx, "UPDATE library SET is_default = 1 WHERE id = ?", id)
	})
	if err != nil {
		return fmt.Errorf("changing the default library: %w", err)
	}
	return nil
}

// DeleteLibrary forgets a library that no rule, file or pending video uses. Nothing on disk changes.
func (s *Store) DeleteLibrary(ctx context.Context, id int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var isDefault, isUsed bool
		if err := tx.QueryRowContext(ctx, `SELECT is_default, EXISTS (
				SELECT 1 FROM item WHERE library_id = library.id AND state IN ('wanted', 'have', 'missing'))
				OR EXISTS (SELECT 1 FROM file WHERE library_id = library.id)
				OR EXISTS (SELECT 1 FROM show WHERE library_id = library.id AND subscribed = 1)
			FROM library WHERE id = ?`, id).Scan(&isDefault, &isUsed); err != nil {
			return translate(err)
		}
		if isDefault {
			return ErrDefaultLibrary
		}
		if isUsed {
			return ErrInUse
		}
		return execOne(ctx, tx, "DELETE FROM library WHERE id = ?", id)
	})
	if err != nil {
		return fmt.Errorf("deleting library %d: %w", id, err)
	}
	return nil
}

// LibraryTotals is how much a library holds.
type LibraryTotals struct {
	Items int
	Bytes int64
}

// TotalsByLibrary counts the videos and bytes in each library that has any. What is left of earlier copies takes
// space, but is no video.
func (s *Store) TotalsByLibrary(ctx context.Context) (map[int64]LibraryTotals, error) {
	totals := map[int64]LibraryTotals{}
	rows, err := s.db.QueryContext(ctx, "SELECT library_id, COUNT(DISTINCT CASE WHEN kind <> 'old' THEN item_id END), SUM(size) FROM file GROUP BY library_id")
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var total LibraryTotals
		err = row.Scan(&id, &total.Items, &total.Bytes)
		totals[id] = total
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("adding up libraries: %w", err)
	}
	return totals, nil
}

// LibraryBusy reports whether files are on their way to a library: an unfinished download, or subtitles that are
// being fetched or filed. A search for subtitles that only waits looks up the folder when its turn comes.
func (s *Store) LibraryBusy(ctx context.Context, id int64) (busy bool, err error) {
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM item JOIN job ON job.item_id = item.id
		WHERE library_id = ? AND job.state IN ('queued', 'running', 'waiting', 'needs_user')
			AND (job.kind <> 'subtitles' OR job.state = 'running' OR EXISTS (SELECT 1 FROM filing_journal WHERE job_id = job.id))) OR EXISTS(SELECT 1 FROM refile WHERE source=? OR target=?)`, id, id, id).Scan(&busy); err != nil {
		return false, fmt.Errorf("looking for downloads into library %d: %w", id, err)
	}
	return busy, nil
}

// ---- Profiles ----

const profileColumns = "id, name, audio_only, max_height, sub_langs, auto_subs, sponsorblock, extra_args"

func scanProfile(row scanner) (profile model.Profile, err error) {
	var languages, arguments string
	if err := row.Scan(&profile.ID, &profile.Name, &profile.AudioOnly, &profile.MaxHeight, &languages, &profile.AutoSubs,
		&profile.SponsorBlock, &arguments); err != nil {
		return profile, translate(err)
	}
	return profile, errors.Join(json.Unmarshal([]byte(languages), &profile.SubLangs), json.Unmarshal([]byte(arguments), &profile.ExtraArgs))
}

func profileValues(profile model.Profile) ([]any, error) {
	languages, errLanguages := toJSON(profile.SubLangs)
	arguments, errArguments := toJSON(profile.ExtraArgs)
	return []any{profile.Name, profile.AudioOnly, profile.MaxHeight, languages, profile.AutoSubs, profile.SponsorBlock, arguments},
		errors.Join(errLanguages, errArguments)
}

// ListProfiles returns every profile by name.
func (s *Store) ListProfiles(ctx context.Context) ([]model.Profile, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+profileColumns+" FROM profile ORDER BY name")
	profiles, err := collect(rows, err, scanProfile)
	if err != nil {
		return nil, fmt.Errorf("listing profiles: %w", err)
	}
	return profiles, nil
}

// GetProfile returns one profile.
func (s *Store) GetProfile(ctx context.Context, id int64) (model.Profile, error) {
	profile, err := scanProfile(s.db.QueryRowContext(ctx, "SELECT "+profileColumns+" FROM profile WHERE id = ?", id))
	if err != nil {
		return profile, fmt.Errorf("reading profile %d: %w", id, err)
	}
	return profile, nil
}

// CreateProfile adds a profile and returns it with its ID.
func (s *Store) CreateProfile(ctx context.Context, profile model.Profile) (model.Profile, error) {
	id, err := insertProfile(ctx, s.db, profile)
	if err != nil {
		return profile, fmt.Errorf("creating profile %q: %w", profile.Name, err)
	}
	profile.ID = id
	return profile, nil
}

func insertProfile(ctx context.Context, q querier, profile model.Profile) (int64, error) {
	values, err := profileValues(profile)
	if err != nil {
		return 0, err
	}
	return insert(ctx, q, `INSERT INTO profile (name, audio_only, max_height, sub_langs, auto_subs, sponsorblock, extra_args)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, values...)
}

// UpdateProfile saves a profile. It affects later downloads only.
func (s *Store) UpdateProfile(ctx context.Context, profile model.Profile) error {
	values, err := profileValues(profile)
	if err == nil {
		err = execOne(ctx, s.db, `UPDATE profile SET name = ?, audio_only = ?, max_height = ?, sub_langs = ?, auto_subs = ?,
			sponsorblock = ?, extra_args = ? WHERE id = ?`, append(values, profile.ID)...)
	}
	if err != nil {
		return fmt.Errorf("updating profile %q: %w", profile.Name, err)
	}
	return nil
}

// DeleteProfile removes a profile that no library uses.
func (s *Store) DeleteProfile(ctx context.Context, id int64) error {
	if err := execOne(ctx, s.db, "DELETE FROM profile WHERE id = ?", id); err != nil {
		return fmt.Errorf("deleting profile %d: %w", id, err)
	}
	return nil
}

// ---- Rules ----

func scanRule(row scanner) (rule model.Rule, err error) {
	var match string
	if err := row.Scan(&rule.ID, &rule.Position, &match, &rule.LibraryID); err != nil {
		return rule, translate(err)
	}
	return rule, json.Unmarshal([]byte(match), &rule.Match)
}

// ListRules returns every rule in the order they are checked.
func (s *Store) ListRules(ctx context.Context) ([]model.Rule, error) {
	return listRules(ctx, s.db)
}

func listRules(ctx context.Context, q querier) ([]model.Rule, error) {
	rows, err := q.QueryContext(ctx, "SELECT id, position, match_json, library_id FROM rule ORDER BY position, id")
	rules, err := collect(rows, err, scanRule)
	if err != nil {
		return nil, fmt.Errorf("listing rules: %w", err)
	}
	return rules, nil
}

// CreateRule adds a rule after the existing ones, whatever its Position says, and returns it.
func (s *Store) CreateRule(ctx context.Context, rule model.Rule) (model.Rule, error) {
	err := s.inTx(ctx, func(tx *sql.Tx) (err error) {
		rule, err = insertRule(ctx, tx, rule)
		return err
	})
	if err != nil {
		return rule, fmt.Errorf("creating rule: %w", err)
	}
	return rule, nil
}

func insertRule(ctx context.Context, tx *sql.Tx, rule model.Rule) (model.Rule, error) {
	match, err := toJSON(rule.Match)
	if err != nil {
		return rule, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(position), 0) + 1 FROM rule").Scan(&rule.Position); err != nil {
		return rule, err
	}
	rule.ID, err = insert(ctx, tx, "INSERT INTO rule (position, match_json, library_id) VALUES (?, ?, ?)",
		rule.Position, match, rule.LibraryID)
	return rule, err
}

// UpdateRule saves a rule's conditions and library. Its position changes only in ReorderRules.
func (s *Store) UpdateRule(ctx context.Context, rule model.Rule) error {
	match, err := toJSON(rule.Match)
	if err == nil {
		err = execOne(ctx, s.db, "UPDATE rule SET match_json = ?, library_id = ? WHERE id = ?", match, rule.LibraryID, rule.ID)
	}
	if err != nil {
		return fmt.Errorf("updating rule %d: %w", rule.ID, err)
	}
	return nil
}

// DeleteRule removes a rule.
func (s *Store) DeleteRule(ctx context.Context, id int64) error {
	if err := execOne(ctx, s.db, "DELETE FROM rule WHERE id = ?", id); err != nil {
		return fmt.Errorf("deleting rule %d: %w", id, err)
	}
	return nil
}

// ReorderRules puts the rules in the given order. ids must name every rule once; otherwise someone
// else changed the list and nothing happens (ErrStale).
func (s *Store) ReorderRules(ctx context.Context, ids []int64) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		rules, err := listRules(ctx, tx)
		if err != nil {
			return err
		}
		current := make([]int64, len(rules))
		for i, rule := range rules {
			current[i] = rule.ID
		}
		slices.Sort(current)
		if !slices.Equal(current, slices.Sorted(slices.Values(ids))) {
			return ErrStale
		}
		for i, id := range ids {
			if err := execOne(ctx, tx, "UPDATE rule SET position = ? WHERE id = ?", i+1, id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reordering rules: %w", err)
	}
	return nil
}
