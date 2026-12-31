// Watching: what is on disk to watch, how far each video was watched, and what comes next. Everything
// here is dlish's own; Jellyfin keeps its own marks.
package store

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

const (
	// watchedShare of a video counts as all of it, since few people sit through the credits.
	watchedShare = 0.9
	// barelyStarted is a look, not a start, so the next visit begins at the beginning.
	barelyStarted = 10 * time.Second
	// progressWait is how long noting a position may wait for the database. The next one comes soon, and
	// playing must not queue behind filing.
	progressWait = 2 * time.Second
)

// Card is one thing to choose on a page: a single video, or a show with its newest episode.
type Card struct {
	GroupID                int64
	Archived, ShowArchived bool
	ItemID                 int64 // the video, or a show's newest episode
	LibraryID              int64
	SeriesKey              string // empty for a single video
	Title                  string
	Channel                string
	Season                 int // of an episode
	Episode                int
	Duration               time.Duration
	Published              time.Time
	ArrivedAt              time.Time
	Position               time.Duration
	Watched                bool
	Count                  int // episodes on disk; 1 for a single video
	Unwatched              int
}

// CardOrder is how cards are sorted.
type CardOrder string

const (
	NewestFirst  CardOrder = "newest"
	ByTitle      CardOrder = "title"
	LongestFirst CardOrder = "longest"
)

var cardOrders = map[CardOrder]string{
	NewestFirst:  "arrived DESC, id DESC",
	ByTitle:      "sort_title COLLATE NOCASE, id",
	LongestFirst: "duration_ms DESC, id DESC",
}

// CardQuery selects cards. Zero values do not filter.
type CardQuery struct {
	LibraryID                    int64
	Unwatched                    bool
	Watched, Archived, Ungrouped bool
	GroupID                      int64
	Order                        CardOrder // empty means NewestFirst
	Offset                       int
	Limit                        int
}

// onDisk is every video that can be watched. folder is set for an episode of a show.
const onDisk = `SELECT i.id, i.library_id, i.series_key, i.title, i.channel, i.season, i.episode, i.duration_ms, i.published_at,
	i.updated_at, COALESCE(w.position_ms, 0) AS position_ms, w.watched_at IS NOT NULL AS watched, w.updated_at AS seen_at, f.folder,
	COALESCE(v.group_id,0) AS video_group, COALESCE(g.group_id,0) AS show_group,
	g.archived_at IS NOT NULL AS show_archived, v.archived_at IS NOT NULL OR g.archived_at IS NOT NULL AS archived
	FROM item i LEFT JOIN watch w ON w.item_id = i.id
	LEFT JOIN show_folder f ON f.library_id = i.library_id AND f.series_key = i.series_key
	LEFT JOIN shelf v ON v.item_id=i.id
	LEFT JOIN show_shelf g ON g.library_id=i.library_id AND g.series_key=i.series_key
	WHERE i.state = 'have' AND i.library_id IS NOT NULL`

const cardColumns = `id, library_id, IIF(folder IS NULL, NULL, series_key), title, channel, season, episode, duration_ms, published_at, folder`

// A grouped episode gets a card of its own only inside its group. In the
// archive, episodes hidden with a whole show stay together under that show.
const browseCards = `WITH on_disk AS (` + onDisk + ` AND (?1 = 0 OR i.library_id = ?1)),
	card AS (
		SELECT id, library_id, series_key, title, channel, season, episode, duration_ms, published_at, NULL AS folder,
			updated_at AS arrived, position_ms, watched, 1 AS episodes, NOT watched AS unwatched, title AS sort_title,
			video_group AS group_id, archived, show_archived, folder IS NOT NULL AND video_group=show_group AND NOT archived AS counted_in_show
		FROM on_disk WHERE folder IS NULL OR (archived AND NOT show_archived) OR (?2 AND video_group > 0 AND NOT archived)
		UNION ALL
		SELECT id, library_id, series_key, title, channel, season, episode, SUM(duration_ms), published_at, folder,
			MAX(updated_at), 0, SUM(watched) = COUNT(*), COUNT(*), SUM(NOT watched), folder, show_group, archived, show_archived, 0
		FROM on_disk WHERE folder IS NOT NULL AND archived = show_archived GROUP BY library_id, series_key)
	`

// ListCards returns one page of shows and single videos, and how many there are on all pages.
func (s *Store) ListCards(ctx context.Context, query CardQuery) (cards []Card, total int, err error) {
	order, known := cardOrders[cmp.Or(query.Order, NewestFirst)]
	if !known {
		return nil, 0, fmt.Errorf("listing cards: there is no order %q", query.Order)
	}
	// With one MAX and no MIN, SQLite takes the other columns from the row that has it: the newest episode.
	rows, err := s.db.QueryContext(ctx, browseCards+`
		SELECT `+cardColumns+`, arrived, position_ms, watched, episodes, unwatched, group_id, archived, show_archived, COUNT(*) OVER ()
		FROM card WHERE archived = ?3 AND (?4 = 0 OR group_id = ?5)
			AND (NOT ?6 OR unwatched > 0) AND (NOT ?7 OR watched)
		ORDER BY `+order+` LIMIT ?8 OFFSET ?9`, query.LibraryID, query.GroupID > 0, query.Archived,
		query.GroupID > 0 || query.Ungrouped, query.GroupID, query.Unwatched, query.Watched, cmp.Or(query.Limit, defaultPageSize), query.Offset)
	cards, err = collect(rows, err, func(row scanner) (Card, error) { return scanCard(row, true, &total) })
	if err != nil {
		return nil, 0, fmt.Errorf("listing cards: %w", err)
	}
	return cards, total, nil
}

// scanCard reads cardColumns and what follows them. Only a show's own card is called after the show.
func scanCard(row scanner, isShow bool, more ...any) (Card, error) {
	var card Card
	var series, folder sql.NullString
	var season, episode, duration, published, arrived sql.NullInt64
	var position int64
	err := row.Scan(append([]any{&card.ItemID, &card.LibraryID, &series, &card.Title, &card.Channel, &season, &episode, &duration,
		&published, &folder, &arrived, &position, &card.Watched, &card.Count, &card.Unwatched, &card.GroupID, &card.Archived, &card.ShowArchived}, more...)...)
	card.SeriesKey, card.Season, card.Episode = series.String, int(season.Int64), int(episode.Int64)
	card.Duration, card.Position = time.Duration(duration.Int64)*time.Millisecond, time.Duration(position)*time.Millisecond
	card.Published, card.ArrivedAt = fromMillis(published), fromMillis(arrived)
	if isShow && folder.Valid {
		card.Title = showTitle(card.SeriesKey, folder.String, card.Channel)
	}
	return card, err
}

// showTitle names a show. A channel has a name; for a playlist only its folder does, which is its title
// made safe, usually with an ID behind it.
func showTitle(seriesKey, folder, channel string) string {
	if strings.Contains(seriesKey, ":channel") && channel != "" {
		return channel
	}
	if at := strings.LastIndex(folder, " ["); at > 0 && strings.HasSuffix(folder, "]") {
		return folder[:at]
	}
	return folder
}

// videoCards reads single videos and episodes, each as itself.
func (s *Store) videoCards(ctx context.Context, more string, args ...any) ([]Card, error) {
	rows, err := s.db.QueryContext(ctx, `WITH on_disk AS (`+onDisk+`) SELECT `+cardColumns+`, updated_at, position_ms, watched, 1, NOT watched, video_group, archived, show_archived
		FROM on_disk `+more, args...)
	return collect(rows, err, func(row scanner) (Card, error) { return scanCard(row, false) })
}

// ListStarted returns videos that were begun and not finished, the last watched first.
func (s *Store) ListStarted(ctx context.Context, limit int) ([]Card, error) {
	cards, err := s.videoCards(ctx, "WHERE NOT archived AND position_ms > 0 ORDER BY seen_at DESC, id DESC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("listing started videos: %w", err)
	}
	return cards, nil
}

// ListNewest returns the videos that arrived last, episodes included.
func (s *Store) ListNewest(ctx context.Context, limit int) ([]Card, error) {
	cards, err := s.videoCards(ctx, "WHERE NOT archived ORDER BY updated_at DESC, id DESC LIMIT ?", limit)
	if err != nil {
		return nil, fmt.Errorf("listing new videos: %w", err)
	}
	return cards, nil
}

// ---- Shows ----

// specialSeason holds what is outside a show's own order.
const specialSeason = 0

// FiledShow is a series in a library, with the episodes on disk in order.
type FiledShow struct {
	Archived  bool
	GroupID   int64
	LibraryID int64
	SeriesKey string
	Folder    string
	Title     string
	Episodes  []Card
	// NextID is the episode to play next: the one begun last, else the first unwatched one after the last
	// watched, else the first unwatched, else the first. Specials (season 0) come only when no regular
	// episode is left.
	NextID int64
}

// GetFiledShow returns a show. It is ErrNotFound if no episode is on disk.
func (s *Store) GetFiledShow(ctx context.Context, libraryID int64, seriesKey string) (FiledShow, error) {
	show := FiledShow{LibraryID: libraryID, SeriesKey: seriesKey}
	fail := func(err error) (FiledShow, error) {
		return show, fmt.Errorf("reading show %s: %w", seriesKey, translate(err))
	}
	if err := s.db.QueryRowContext(ctx, "SELECT folder, COALESCE(group_id,0), archived_at IS NOT NULL FROM show_folder LEFT JOIN show_shelf USING(library_id,series_key) WHERE library_id = ? AND series_key = ?",
		libraryID, seriesKey).Scan(&show.Folder, &show.GroupID, &show.Archived); err != nil {
		return fail(err)
	}
	var err error
	if show.Episodes, err = s.videoCards(ctx, "WHERE library_id = ? AND series_key = ? ORDER BY season, episode, id", libraryID, seriesKey); err != nil {
		return fail(err)
	}
	if len(show.Episodes) == 0 {
		return fail(ErrNotFound)
	}
	show.Title = showTitle(seriesKey, show.Folder, show.Episodes[len(show.Episodes)-1].Channel)
	active := show
	active.Episodes = slices.DeleteFunc(slices.Clone(show.Episodes), func(c Card) bool { return c.Archived })
	if len(active.Episodes) > 0 {
		show.NextID, err = s.nextUp(ctx, active)
	}
	if err != nil {
		return fail(err)
	}
	return show, nil
}

// ShowPlace is where GetFiledShow finds a show.
type ShowPlace struct {
	LibraryID int64
	SeriesKey string
}

// ShowPlaces returns the filed show of every subscription that has one, by the subscription's ID. After
// a change of library that is the one with the newest video. Videos that another subscription filed do
// not count, since they are episodes of that one. A pasted video joined its channel, not a playlist.
func (s *Store) ShowPlaces(ctx context.Context) (map[int64]ShowPlace, error) {
	// With one MAX, SQLite takes the other columns from the row that has it.
	rows, err := s.db.QueryContext(ctx, `SELECT e.show_id, i.library_id, i.series_key, MAX(i.updated_at)
		FROM show_entry e JOIN show ON show.id = e.show_id AND show.subscribed = 1 JOIN item i ON i.id = e.item_id
		JOIN show_folder f ON f.library_id = i.library_id AND f.series_key = i.series_key
		WHERE i.state = 'have' AND (i.show_id = e.show_id OR i.show_id IS NULL AND show.source = 'channel')
		GROUP BY e.show_id`)
	places := map[int64]ShowPlace{}
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var place ShowPlace
		var newest int64
		err = row.Scan(&id, &place.LibraryID, &place.SeriesKey, &newest)
		places[id] = place
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for the shows of subscriptions: %w", err)
	}
	return places, nil
}

func (s *Store) nextUp(ctx context.Context, show FiledShow) (int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT w.item_id FROM watch w JOIN item i ON i.id = w.item_id
		WHERE i.library_id = ? AND i.series_key = ? AND i.state = 'have' AND (w.position_ms > 0 OR w.watched_at IS NOT NULL)
		ORDER BY w.updated_at DESC, i.season DESC, i.episode DESC`, show.LibraryID, show.SeriesKey)
	seen, err := collect(rows, err, func(row scanner) (id int64, err error) {
		err = row.Scan(&id)
		return id, err
	})
	if err != nil {
		return 0, err
	}
	var regular, specials []Card
	for _, episode := range show.Episodes {
		if len(seen) > 0 && episode.ItemID == seen[0] && episode.Position > 0 {
			return episode.ItemID, nil
		}
		if episode.Season == specialSeason {
			specials = append(specials, episode)
		} else {
			regular = append(regular, episode)
		}
	}
	return cmp.Or(firstLeft(regular, seen), firstLeft(specials, seen), append(regular, specials...)[0].ItemID), nil
}

// firstLeft picks what to play from episodes in order: the one of them that was seen last if it is not
// finished, else the first unwatched one after it, else the first unwatched. It is 0 if all are watched.
// seen lists what was begun or watched, the latest first.
func firstLeft(episodes []Card, seen []int64) int64 {
	last := -1
	for _, id := range seen {
		if last = slices.IndexFunc(episodes, func(episode Card) bool { return episode.ItemID == id }); last >= 0 {
			break
		}
	}
	if last >= 0 && episodes[last].Position > 0 {
		return episodes[last].ItemID
	}
	for _, episode := range slices.Concat(episodes[last+1:], episodes[:last+1]) {
		if !episode.Watched {
			return episode.ItemID
		}
	}
	return 0
}

// ---- One video ----

// Playable is a filed video and what surrounds it.
type Playable struct {
	Item     Item
	Card     Card
	Files    []File
	ShowName string // empty for a single video
	// Next is the episode after this one, if there is one on disk. A special leads only to other specials.
	Next *Card
}

// GetPlayable returns a video that is on disk. Any other is ErrNotFound.
func (s *Store) GetPlayable(ctx context.Context, id int64) (Playable, error) {
	var found Playable
	fail := func(err error) (Playable, error) { return found, fmt.Errorf("reading video %d: %w", id, err) }
	cards, err := s.videoCards(ctx, "WHERE id = ?", id)
	if err != nil {
		return fail(err)
	}
	if len(cards) == 0 {
		return fail(ErrNotFound)
	}
	found.Card = cards[0]
	if found.Item, err = s.GetItem(ctx, id); err != nil {
		return fail(err)
	}
	if found.Files, err = s.ListFiles(ctx, id); err != nil {
		return fail(err)
	}
	if found.Card.SeriesKey == "" {
		return found, nil
	}
	var folder string
	if err := s.db.QueryRowContext(ctx, "SELECT folder FROM show_folder WHERE library_id = ? AND series_key = ?",
		found.Card.LibraryID, found.Card.SeriesKey).Scan(&folder); err != nil {
		return fail(translate(err))
	}
	found.ShowName = showTitle(found.Card.SeriesKey, folder, found.Card.Channel)
	next, err := s.videoCards(ctx, `WHERE NOT archived AND library_id = ?1 AND series_key = ?2 AND (season, episode) > (?3, ?4) AND (season = 0) = (?3 = 0)
		ORDER BY season, episode LIMIT 1`, found.Card.LibraryID, found.Card.SeriesKey, found.Card.Season, found.Card.Episode)
	if err != nil {
		return fail(err)
	}
	if len(next) > 0 {
		found.Next = &next[0]
	}
	return found, nil
}

// MediaFile returns the library and place of a video that is on disk.
func (s *Store) MediaFile(ctx context.Context, id int64) (model.Library, File, error) {
	var file File
	err := s.db.QueryRowContext(ctx, `SELECT f.library_id, f.rel_path, f.kind, f.size FROM file f JOIN item i ON i.id = f.item_id
		WHERE i.id = ? AND i.state = 'have' AND f.kind = 'media'`, id).Scan(&file.LibraryID, &file.Path, &file.Kind, &file.Size)
	if err != nil {
		return model.Library{}, file, fmt.Errorf("finding the file of video %d: %w", id, translate(err))
	}
	library, err := s.GetLibrary(ctx, file.LibraryID)
	return library, file, err
}

// ---- Progress ----

// SaveProgress notes how far a video was watched. Near its end it becomes watched and starts over the next
// time. It gives up soon if the database is busy.
func (s *Store) SaveProgress(ctx context.Context, id int64, position, duration time.Duration) (watched bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, progressWait)
	defer cancel()
	now := s.now().UnixMilli()
	var finished any
	if duration > 0 && position.Seconds() >= duration.Seconds()*watchedShare {
		position, finished = 0, now
	} else if position < barelyStarted {
		position = 0
	}
	if err := putWatch(ctx, s.db, `position_ms = excluded.position_ms, watched_at = COALESCE(excluded.watched_at, watched_at)`,
		id, position, finished, now); err != nil {
		return false, fmt.Errorf("noting how far video %d was watched: %w", id, err)
	}
	return finished != nil, nil
}

// SetWatched marks videos by hand, and forgets how far they were.
func (s *Store) SetWatched(ctx context.Context, ids []int64, watched bool) error {
	now := s.now().UnixMilli()
	var at any
	if watched {
		at = now
	}
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		for _, id := range ids {
			if err := putWatch(ctx, tx, `position_ms = 0, watched_at = excluded.watched_at`, id, 0, at, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("marking videos: %w", err)
	}
	return nil
}

// putWatch writes a video's row, or changes the one it has as update says. Only a video that is on disk can
// be watched: any other is ErrNotFound.
func putWatch(ctx context.Context, q querier, update string, id int64, position time.Duration, watchedAt any, now int64) error {
	done, err := q.ExecContext(ctx, `INSERT INTO watch (item_id, position_ms, watched_at, updated_at)
		SELECT id, ?, ?, ? FROM item WHERE id = ? AND state = 'have'
		ON CONFLICT (item_id) DO UPDATE SET updated_at = excluded.updated_at, `+update,
		position.Milliseconds(), watchedAt, now, id)
	if err != nil {
		return translate(err)
	}
	if changed, err := done.RowsAffected(); err != nil || changed == 0 {
		return cmp.Or(err, ErrNotFound)
	}
	return nil
}
