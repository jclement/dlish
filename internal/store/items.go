// Items: one row per video for ever, its permanent episode number, and the files it has.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

var (
	// ErrTombstone means a video was deleted, ignored or lost, and so is not fetched again until
	// someone asks for it with WantItem.
	ErrTombstone = errors.New("this video was removed from the archive and will not be downloaded again unless you ask")
	// ErrJobOpen means a video still has a download that is not finished or cancelled.
	ErrJobOpen = errors.New("this video has an unfinished download. Cancel it first")
	// ErrDoomed means that someone agreed to delete a video, and its turn has not come.
	ErrDoomed = errors.New("this video is about to be deleted")
)

// Route is where an item goes and why.
type Route struct {
	LibraryID int64
	RuleID    int64 // zero when no rule chose it
	Reason    string
}

// Item is one video dlish knows, whether or not it has it.
type Item struct {
	ID    int64
	Media model.Media
	State model.ItemState
	Route Route
	// SeriesKey, Season and Episode are zero until AllocateEpisodes, and then never change.
	SeriesKey       string
	Season, Episode int
	ShowID          int64 // the show that files it; zero for a single link
	// Detailed is false while only a listing described the video. Media then holds little but a title.
	Detailed bool
	// NotBefore leaves the video out if it turns out to be older. Usually zero.
	NotBefore time.Time
	// Asked is set if a person asked for this very video, or for a list of videos once. No subscription
	// then leaves it out or deletes it.
	Asked     bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

const itemColumns = `id, media_json, state, library_id, rule_id, route_reason, series_key, season, episode, show_id, detailed,
	not_before, asked, created_at, updated_at`

func scanItem(row scanner) (Item, error) {
	var item Item
	var media string
	var library, rule, season, episode, show, notBefore, created, updated sql.NullInt64
	var series sql.NullString
	if err := row.Scan(&item.ID, &media, &item.State, &library, &rule, &item.Route.Reason, &series, &season, &episode,
		&show, &item.Detailed, &notBefore, &item.Asked, &created, &updated); err != nil {
		return item, translate(err)
	}
	item.Route.LibraryID, item.Route.RuleID = library.Int64, rule.Int64
	item.SeriesKey, item.Season, item.Episode = series.String, int(season.Int64), int(episode.Int64)
	item.ShowID, item.NotBefore = show.Int64, fromMillis(notBefore)
	item.CreatedAt, item.UpdatedAt = fromMillis(created), fromMillis(updated)
	return item, json.Unmarshal([]byte(media), &item.Media)
}

// AddItem records a video a person asked for as wanted. If it is already known, in any state, the existing item comes
// back unchanged and created is false: a deleted video stays deleted.
func (s *Store) AddItem(ctx context.Context, media model.Media, route Route) (item Item, created bool, err error) {
	if media.Extractor == "" || media.ID == "" {
		return item, false, errors.New("adding item: a video needs an extractor and an ID")
	}
	encoded, err := toJSON(media)
	if err != nil {
		return item, false, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now().UnixMilli()
		result, err := tx.ExecContext(ctx, `INSERT INTO item
			(extractor, video_id, title, channel, published_at, live_status, media_json, state, library_id, rule_id, route_reason, asked, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'wanted', ?, ?, ?, 1, ?, ?) ON CONFLICT (extractor, video_id) DO NOTHING`,
			media.Extractor, media.ID, media.Title, media.Channel, millis(media.PublishedAt), media.LiveStatus, encoded,
			nullID(route.LibraryID), nullID(route.RuleID), route.Reason, now, now)
		if err != nil {
			return translate(err)
		}
		added, err := result.RowsAffected()
		if err != nil {
			return err
		}
		created = added == 1
		item, err = findItem(ctx, tx, media.Extractor, media.ID)
		return err
	})
	if err != nil {
		return item, false, fmt.Errorf("adding item %s %s: %w", media.Extractor, media.ID, err)
	}
	return item, created, nil
}

// GetItem returns one item.
func (s *Store) GetItem(ctx context.Context, id int64) (Item, error) {
	item, err := getItem(ctx, s.db, id)
	if err != nil {
		return item, fmt.Errorf("reading item %d: %w", id, err)
	}
	return item, nil
}

func getItem(ctx context.Context, q querier, id int64) (Item, error) {
	return scanItem(q.QueryRowContext(ctx, "SELECT "+itemColumns+" FROM item WHERE id = ?", id))
}

// FindItem looks a video up by its site's ID. It returns ErrNotFound if dlish has never seen it.
func (s *Store) FindItem(ctx context.Context, extractor, videoID string) (Item, error) {
	item, err := findItem(ctx, s.db, extractor, videoID)
	if err != nil {
		return item, fmt.Errorf("finding item %s %s: %w", extractor, videoID, err)
	}
	return item, nil
}

func findItem(ctx context.Context, q querier, extractor, videoID string) (Item, error) {
	return scanItem(q.QueryRowContext(ctx, "SELECT "+itemColumns+" FROM item WHERE extractor = ? AND video_id = ?", extractor, videoID))
}

// ItemQuery selects items. Zero values do not filter.
type ItemQuery struct {
	IncludeWantedCopies bool   // also include cancelled downloads with a copy still on disk
	Search              string // part of a title or channel, or a whole video ID
	States              []model.ItemState
	LibraryID           int64
	ShowID              int64 // listed by this show, whoever files them
	BeforeID            int64 // for the next page: the last ID of this one
	Offset              int   // or how many to pass over
	Limit               int   // zero means 100
	// LastChanged orders by when an item last changed, such as when its video arrived, instead of
	// by when it was added. Items added together stay in the order they were given.
	LastChanged bool
}

func (query ItemQuery) where() (string, []any) {
	where, args := []string{"1 = 1"}, []any{}
	if query.Search != "" {
		pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(query.Search) + "%"
		where = append(where, `(title LIKE ? ESCAPE '\' OR channel LIKE ? ESCAPE '\' OR video_id = ?)`)
		args = append(args, pattern, pattern, query.Search)
	}
	if len(query.States) > 0 {
		states := "state IN (" + placeholders(len(query.States)) + ")"
		if query.IncludeWantedCopies {
			states = "(" + states + " OR (state='wanted' AND EXISTS (SELECT 1 FROM file WHERE item_id=item.id AND kind<>'old')))"
		}
		where = append(where, states)
		for _, state := range query.States {
			args = append(args, state)
		}
	}
	if query.LibraryID != 0 {
		where, args = append(where, "library_id = ?"), append(args, query.LibraryID)
	}
	if query.ShowID != 0 {
		where, args = append(where, "id IN (SELECT item_id FROM show_entry WHERE show_id = ?)"), append(args, query.ShowID)
	}
	if query.BeforeID != 0 {
		where, args = append(where, "id < ?"), append(args, query.BeforeID)
	}
	return strings.Join(where, " AND "), args
}

const defaultPageSize = 100

// ListItems returns items, newest first.
func (s *Store) ListItems(ctx context.Context, query ItemQuery) ([]Item, error) {
	where, args := query.where()
	order := "id DESC"
	if query.LastChanged {
		order = "updated_at DESC, id"
	}
	rows, err := s.db.QueryContext(ctx, "SELECT "+itemColumns+" FROM item WHERE "+where+
		" ORDER BY "+order+" LIMIT ? OFFSET ?", append(args, cmp.Or(query.Limit, defaultPageSize), query.Offset)...)
	items, err := collect(rows, err, scanItem)
	if err != nil {
		return nil, fmt.Errorf("listing items: %w", err)
	}
	return items, nil
}

// CountItems says how many items a query selects on all its pages.
func (s *Store) CountItems(ctx context.Context, query ItemQuery) (int, error) {
	where, args := query.where()
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM item WHERE "+where, args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("counting items: %w", err)
	}
	return count, nil
}

func placeholders(count int) string { return strings.TrimSuffix(strings.Repeat("?,", count), ",") }

// UpdateItemMedia saves what the video's own page says. A listing may have known the video by another
// identity, so the first time this may change it, and returns ErrDuplicate if that is another item's.
// Afterwards the identity is fixed.
func (s *Store) UpdateItemMedia(ctx context.Context, id int64, media model.Media) error {
	encoded, err := toJSON(media)
	if err == nil {
		err = execOne(ctx, s.db, `UPDATE item SET extractor = ?, video_id = ?, title = ?, channel = ?, published_at = ?, live_status = ?,
			media_json = ?, detailed = 1, updated_at = ? WHERE id = ? AND (detailed = 0 OR extractor = ? AND video_id = ?)`,
			media.Extractor, media.ID, media.Title, media.Channel, millis(media.PublishedAt), media.LiveStatus,
			encoded, s.now().UnixMilli(), id, media.Extractor, media.ID)
	}
	if err != nil {
		return fmt.Errorf("updating item %d: %w", id, err)
	}
	return nil
}

// WantItem asks for a video again, whatever its state, and routes it afresh. Call it only when a
// person asked: it is the one way back from deleted, ignored or missing.
func (s *Store) WantItem(ctx context.Context, id int64, route Route) error {
	err := s.changeItem(ctx, id, func(tx *sql.Tx, _ Item) error {
		if _, err := takeOff(ctx, tx, id); err != nil {
			return err
		}
		if err := noteDeletedCopy(ctx, tx, id); err != nil {
			return err
		}
		return execOne(ctx, tx, `UPDATE item SET state = 'wanted', library_id = ?, rule_id = ?, route_reason = ?, not_before = NULL, asked = 1, updated_at = ? WHERE id = ?`,
			nullID(route.LibraryID), nullID(route.RuleID), route.Reason, s.now().UnixMilli(), id)
	})
	if err != nil {
		return fmt.Errorf("asking for item %d again: %w", id, err)
	}
	return nil
}

// IgnoreItem marks a video as never wanted, and forgets its files. Nothing on disk changes.
func (s *Store) IgnoreItem(ctx context.Context, id int64) error {
	err := s.changeItem(ctx, id, func(tx *sql.Tx, _ Item) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id = ? AND kind <> 'old'", id); err != nil {
			return err
		}
		return execOne(ctx, tx, "UPDATE item SET state = 'ignored', updated_at = ? WHERE id = ?", s.now().UnixMilli(), id)
	})
	if err != nil {
		return fmt.Errorf("ignoring item %d: %w", id, err)
	}
	return nil
}

// MarkMissing records that a filed video is gone from disk. Check that its library is mounted
// first. An item in any other state is left as it is.
func (s *Store) MarkMissing(ctx context.Context, id int64) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE item SET state = 'missing', updated_at = ? WHERE id = ? AND state = 'have' AND NOT EXISTS (SELECT 1 FROM refile WHERE item_id=item.id AND started=1 AND outcome='')",
		s.now().UnixMilli(), id); err != nil {
		return fmt.Errorf("marking item %d missing: %w", id, err)
	}
	return nil
}

// changeItem runs change on an item that has no open job.
func (s *Store) changeItem(ctx context.Context, id int64, change func(*sql.Tx, Item) error) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		item, err := getItem(ctx, tx, id)
		if err != nil {
			return err
		}
		if _, err := openJob(ctx, tx, id); err == nil {
			return ErrJobOpen
		} else if !errors.Is(err, ErrNotFound) {
			return err
		}
		return change(tx, item)
	})
}

// ---- Episode numbers ----

const (
	perDay = 100 // two digits follow the date: MMDDNN
	// firstOverflow is E124001. A day's 100th video and later ones are numbered from here, where
	// no date can reach: the last is E123199. All busy days of a year share the range.
	firstOverflow = 124001
)

// Numberings of a series.
const (
	numberedByDate = "date" // S{year}E{MMDD}{NN}
	numberedBySite = "site"
)

// AllocateEpisodes gives items their permanent numbers in a series, S{year}E{MMDD}{NN}, and
// returns them in the order of ids. An item that has a number keeps it, even one from another
// series. New ones are numbered by publication time, and by their order in ids when that is equal.
// An item with no publication date uses the date it was added.
//
// With siteNumbers, a series whose first episode has a season and episode number from its site uses
// those from then on.
func (s *Store) AllocateEpisodes(ctx context.Context, seriesKey string, siteNumbers bool, ids []int64) ([]Item, error) {
	if seriesKey == "" {
		return nil, errors.New("allocating episodes: a series needs a key")
	}
	items := make([]Item, len(ids))
	err := s.inTx(ctx, func(tx *sql.Tx) error { return allocateEpisodes(ctx, tx, seriesKey, siteNumbers, ids, items) })

	if err != nil {
		return nil, fmt.Errorf("allocating episodes: %w", err)
	}
	return items, nil
}

// PreviewEpisodes runs the batch allocator in a transaction that never commits.
// In particular, two new episodes on one day must not preview the same number.
func (s *Store) PreviewEpisodes(ctx context.Context, key string, site bool, ids []int64) ([]Item, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	items := make([]Item, len(ids))
	if err = allocateEpisodes(ctx, tx, key, site, ids, items); err != nil {
		return nil, err
	}
	return items, nil
}

func allocateEpisodes(ctx context.Context, tx *sql.Tx, seriesKey string, siteNumbers bool, ids []int64, items []Item) error {
	order := make([]int, len(ids))
	for i, id := range ids {
		item, err := getItem(ctx, tx, id)
		if err != nil {
			return fmt.Errorf("item %d: %w", id, err)
		}
		items[i], order[i] = item, i
	}
	slices.SortStableFunc(order, func(a, b int) int { return items[a].episodeDate().Compare(items[b].episodeDate()) })
	for _, i := range order {
		if items[i].Episode != 0 {
			continue
		}
		numbering, err := numberingOf(ctx, tx, seriesKey, siteNumbers, items[i].Media)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO series (series_key, numbering) VALUES (?, ?) ON CONFLICT DO NOTHING",
			seriesKey, numbering); err != nil {
			return err
		}
		season, episode, err := nextNumber(ctx, tx, seriesKey, numbering, items[i].Media, items[i].episodeDate())
		if err != nil {
			return err
		}
		if err := execOne(ctx, tx, "UPDATE item SET series_key = ?, season = ?, episode = ? WHERE id = ? AND episode IS NULL",
			seriesKey, season, episode, items[i].ID); err != nil {
			return fmt.Errorf("item %d: %w", items[i].ID, err)
		}
		items[i].SeriesKey, items[i].Season, items[i].Episode = seriesKey, season, episode
	}
	return nil
}

// PreviewEpisode returns the number a video would get now, without taking it. date is when it was
// published or, if the site does not say, added.
func (s *Store) PreviewEpisode(ctx context.Context, seriesKey string, siteNumbers bool, media model.Media, date time.Time) (season, episode int, err error) {
	numbering, err := numberingOf(ctx, s.db, seriesKey, siteNumbers, media)
	if err == nil {
		season, episode, err = nextNumber(ctx, s.db, seriesKey, numbering, media, date)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("previewing episode number: %w", err)
	}
	return season, episode, nil
}

func (i Item) episodeDate() time.Time {
	if i.Media.PublishedAt.IsZero() {
		return i.CreatedAt
	}
	return i.Media.PublishedAt.UTC()
}

// numberingOf returns how a series is numbered, or would be if media were its first episode.
func numberingOf(ctx context.Context, q querier, seriesKey string, siteNumbers bool, media model.Media) (string, error) {
	var numbering string
	err := q.QueryRowContext(ctx, "SELECT numbering FROM series WHERE series_key = ?", seriesKey).Scan(&numbering)
	if !errors.Is(err, sql.ErrNoRows) {
		return numbering, err
	}
	if siteNumbers && (media.Season > 0 || media.IsSpecial) && media.Episode > 0 {
		return numberedBySite, nil
	}
	return numberedByDate, nil
}

func nextNumber(ctx context.Context, q querier, seriesKey, numbering string, media model.Media, date time.Time) (season, episode int, err error) {
	if numbering == numberedBySite {
		return nextSiteEpisode(ctx, q, seriesKey, media)
	}
	return nextEpisode(ctx, q, seriesKey, date)
}

// nextSiteEpisode returns the site's number if it names a season too and the number is free. Otherwise
// it continues the season, which is the series' latest when the site names none. Specials are season 0.
func nextSiteEpisode(ctx context.Context, q querier, seriesKey string, media model.Media) (season, episode int, err error) {
	wanted := media.Episode
	if season = media.Season; season == 0 && !media.IsSpecial {
		wanted = 0
		if err := q.QueryRowContext(ctx, "SELECT MAX(COALESCE(MAX(season), 1), 1) FROM item WHERE series_key = ?", seriesKey).Scan(&season); err != nil {
			return 0, 0, err
		}
	}
	var taken bool
	var last int
	err = q.QueryRowContext(ctx, "SELECT COALESCE(MAX(episode = ?), 0), COALESCE(MAX(episode), 0) FROM item WHERE series_key = ? AND season = ?",
		wanted, seriesKey, season).Scan(&taken, &last)
	if wanted > 0 && !taken {
		return season, wanted, err
	}
	return season, last + 1, err
}

// nextEpisode is safe because its callers hold the write lock, and the unique index on item backs
// that up. It continues after the highest number, not into gaps, so no number is ever reused.
func nextEpisode(ctx context.Context, q querier, seriesKey string, date time.Time) (season, episode int, err error) {
	date = date.UTC()
	season = date.Year()
	day := (int(date.Month())*100 + date.Day()) * perDay
	highest := func(from, to int) (int, error) {
		var number int
		err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(episode), ?) FROM item
			WHERE series_key = ? AND season = ? AND episode BETWEEN ? AND ?`, from-1, seriesKey, season, from, to).Scan(&number)
		return number, err
	}
	last, err := highest(day+1, day+perDay-1)
	if err != nil {
		return 0, 0, err
	}
	if last < day+perDay-1 {
		return season, last + 1, nil
	}
	const noLimit = 1 << 31
	last, err = highest(firstOverflow, noLimit)
	return season, last + 1, err
}

// ---- Show folders ----

// ClaimShowFolder returns the folder of a series in a library. The first call takes the first
// candidate no other series has; later calls return the same folder whatever the candidates say,
// because renaming a show's folder loses watched state.
func (s *Store) ClaimShowFolder(ctx context.Context, libraryID int64, seriesKey string, candidates []string) (string, error) {
	var folder string
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT folder FROM show_folder WHERE library_id = ? AND series_key = ?", libraryID, seriesKey).Scan(&folder)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		for _, candidate := range candidates {
			result, err := tx.ExecContext(ctx, `INSERT INTO show_folder (library_id, series_key, folder, folder_key)
				VALUES (?, ?, ?, ?) ON CONFLICT (library_id, folder_key) DO NOTHING`, libraryID, seriesKey, candidate, strings.ToLower(candidate))
			if err != nil {
				return translate(err)
			}
			if added, err := result.RowsAffected(); err != nil || added == 1 {
				folder = candidate
				return err
			}
		}
		return ErrDuplicate
	})
	if err != nil {
		return "", fmt.Errorf("choosing a show folder for %s: %w", seriesKey, err)
	}
	return folder, nil
}

// PreviewShowFolder returns what ClaimShowFolder would, without claiming it. It returns "" if every
// candidate belongs to another series.
func (s *Store) PreviewShowFolder(ctx context.Context, libraryID int64, seriesKey string, candidates []string) (string, error) {
	var folder string
	err := s.db.QueryRowContext(ctx, "SELECT folder FROM show_folder WHERE library_id = ? AND series_key = ?", libraryID, seriesKey).Scan(&folder)
	if err == nil || !errors.Is(err, sql.ErrNoRows) {
		return folder, err
	}
	name, err := s.RenamedFolder(ctx, libraryID, seriesKey, candidates)
	if errors.Is(err, ErrDuplicate) {
		return "", nil
	}
	return name, err
}

// RenamedFolder ignores the series' own reservation, but no other show's.
func (s *Store) RenamedFolder(ctx context.Context, libraryID int64, seriesKey string, candidates []string) (string, error) {
	for _, candidate := range candidates {
		var taken bool
		if err := s.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM show_folder WHERE library_id = ? AND folder_key = ? AND series_key <> ?)",
			libraryID, strings.ToLower(candidate), seriesKey).Scan(&taken); err != nil {
			return "", fmt.Errorf("looking for a show folder: %w", err)
		}
		if !taken {
			return candidate, nil
		}
	}
	return "", ErrDuplicate
}

// ---- Files ----

// File is one file on disk that belongs to an item.
type File struct {
	LibraryID int64
	Path      string // relative to the library, with "/"
	Kind      string // filing.FileKind, or FileOld
	Size      int64
	ProfileID int64 // the quality it was downloaded with; zero if unknown
	// Found is set if it was there before dlish came to file it, so that dlish never deletes it.
	Found bool
	// IsUnsure is set if nobody noted that, as for files from before dlish did. They count as dlish's, but
	// only a person deletes them.
	IsUnsure bool
	// ModifiedAt is when it was last changed, by the disk's own account after filing. Zero if unknown.
	ModifiedAt time.Time
}

// FileOld is the kind of a file from a copy that was deleted, once dlish has filed a new one. It is on record only
// until it is deleted. Nothing shows it or counts it as the video's, except that a deleted video lists all that is left.
const FileOld = "old"

// sameTime is how far apart two times of one unchanged file can be. FAT and some network shares keep
// only every second one.
const sameTime = 2 * time.Second

// ListFiles returns an item's files by path. Those of an earlier copy are left out: see FileOld.
func (s *Store) ListFiles(ctx context.Context, itemID int64) ([]File, error) {
	files, err := listFiles(ctx, s.db, itemID)
	if err != nil {
		return nil, fmt.Errorf("listing files of item %d: %w", itemID, err)
	}
	return files, nil
}

func listFiles(ctx context.Context, q querier, itemID int64) ([]File, error) {
	return filesWhere(ctx, q, itemID, "(kind <> 'old' OR "+isBuried+")")
}

// isBuried is SQL that holds for the files of a deleted video.
const isBuried = "EXISTS (SELECT 1 FROM item WHERE id = item_id AND state = 'deleted')"

func filesWhere(ctx context.Context, q querier, itemID int64, condition string, args ...any) ([]File, error) {
	rows, err := q.QueryContext(ctx, `SELECT library_id, rel_path, kind, size, profile_id, found = 1, found = 2, modified_at FROM file
		WHERE item_id = ? AND `+condition+" ORDER BY rel_path", append([]any{itemID}, args...)...)
	return collect(rows, err, func(row scanner) (file File, err error) {
		var profile, modified sql.NullInt64
		err = row.Scan(&file.LibraryID, &file.Path, &file.Kind, &file.Size, &profile, &file.Found, &file.IsUnsure, &modified)
		file.ProfileID, file.ModifiedAt = profile.Int64, fromMillis(modified)
		return file, err
	})
}

// noteDeletedCopy marks the files of a deleted video that someone asks for again, with found = 3, so that replaceFiles
// can tell them from those of a video that was only missing. Files that dlish did not write are never deleted, so they
// need no mark. Call it while the video still counts as deleted.
func noteDeletedCopy(ctx context.Context, tx *sql.Tx, itemID int64) error {
	_, err := tx.ExecContext(ctx, "UPDATE file SET found = 3 WHERE item_id = ? AND found <> 1 AND "+isBuried, itemID)
	return err
}

// replaceFiles records an item's files in place of any earlier ones. Those of a copy that was deleted stay on record as
// FileOld, so that they go. Nobody agreed to delete those of a copy that was missing or is fetched again: they stay on
// disk, and only their record goes. A path that belongs to another item is an error: two items must never own one file.
//
// A file found in place that this item's own earlier download put there still counts as dlish's.
func replaceFiles(ctx context.Context, tx *sql.Tx, itemID int64, files []File) error {
	for i, file := range files {
		var err error
		if files[i].Found, err = isFound(ctx, tx, itemID, file); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE file SET kind = 'old' WHERE item_id = ? AND found = 3", itemID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id = ? AND kind <> 'old'", itemID); err != nil {
		return err
	}
	for _, file := range files {
		if err := takePath(ctx, tx, itemID, file); err != nil {
			return fmt.Errorf("taking over %s: %w", file.Path, err)
		}
		if _, err := insert(ctx, tx, "INSERT INTO file (item_id, library_id, rel_path, kind, size, profile_id, found, modified_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			itemID, file.LibraryID, file.Path, file.Kind, file.Size, nullID(file.ProfileID), file.Found, millis(file.ModifiedAt)); err != nil {
			return fmt.Errorf("recording %s: %w", file.Path, err)
		}
	}
	return nil
}

// Only a file that dlish wrote for this video and that still has its size and time can be its own.
const matchesOwn = "size = ? AND found IN (0, 3) AND ABS(modified_at - ?) <= ?"

// OtherNames returns possible other names of a file. Only a comparison on disk can settle it.
func (s *Store) OtherNames(ctx context.Context, itemID int64, file File) ([]File, error) {
	return filesWhere(ctx, s.db, itemID, "NOT (library_id = ? AND rel_path = ?) AND "+matchesOwn,
		file.LibraryID, file.Path, file.Size, millis(file.ModifiedAt), sameTime.Milliseconds())
}

// isFound reports whether a file that was there when dlish came to file it is somebody else's, and not from this item's
// own earlier download.
func isFound(ctx context.Context, tx *sql.Tx, itemID int64, file File) (isFound bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT ? AND NOT EXISTS (SELECT 1 FROM file
		WHERE item_id = ? AND library_id = ? AND rel_path = ? AND `+matchesOwn+`)`,
		file.Found, itemID, file.LibraryID, file.Path, file.Size, millis(file.ModifiedAt), sameTime.Milliseconds()).Scan(&isFound)
	return isFound, err
}

// takePath removes the records of a path before an item gets it. Filing never overwrites, so another item's file
// was gone before this one took its place. That item is then missing, unless the file was from an earlier copy of it.
// A path that this very copy has already stays, so that naming it twice is an error.
func takePath(ctx context.Context, tx *sql.Tx, itemID int64, file File) error {
	if _, err := tx.ExecContext(ctx, `UPDATE item SET state = 'missing' WHERE state = 'have' AND id =
		(SELECT item_id FROM file WHERE library_id = ? AND rel_path = ? AND item_id <> ? AND kind <> 'old')`, file.LibraryID, file.Path, itemID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "DELETE FROM file WHERE library_id = ? AND rel_path = ? AND (item_id <> ? OR kind = 'old')", file.LibraryID, file.Path, itemID)
	return err
}
