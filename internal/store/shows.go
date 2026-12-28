// Shows: channels and playlists added as a whole, what their sites listed, and when to look again.
//
// An entry of a listing is never removed here. A site that lists less than before had a problem or
// lost a video, and neither is a reason to forget one.
package store

import (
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

// Show is a channel or playlist someone added as a whole.
type Show struct {
	ID        int64
	Listing   model.Listing // without its entries
	LibraryID int64         // for new videos; zero if that library is gone
	ProfileID int64         // zero means the library's
	// Subscribed is false after "download once" and after unsubscribing.
	Subscribed, Paused bool
	// Since makes checks leave out videos published before it. Zero wants everything.
	Since       time.Time
	NextCheckAt time.Time
	CheckedAt   time.Time // the last check that worked
	ListedAt    time.Time // the last check that read a listing, not only a feed
	Problem     string    // why the last check failed; empty if it worked
	// Unlisted is set while only new videos are wanted and the site has not listed any yet. The first
	// ones it lists are then not new.
	Unlisted bool
	// LoginSite is a site that wants a signed-in account. The show's downloads from it are held until
	// someone does something about that. Empty if none are.
	LoginSite string
	Skip      model.Skip // what checks leave out
	Keep      Keep
	CreatedAt time.Time
}

const showColumns = `id, extractor, source_id, source, url, site, title, channel, channel_id, thumbnail, library_id, profile_id,
	subscribed, paused, since, next_check_at, checked_at, listed_at, problem, unlisted, login_site,
	skip_json, keep_last, keep_days, delete_unwatched, poster, fanart, created_at`

func scanShow(row scanner) (Show, error) {
	var show Show
	var library, profile, since, next, checked, listed, created sql.NullInt64
	var skip string
	about := &show.Listing
	err := row.Scan(&show.ID, &about.Extractor, &about.ID, &about.Source, &about.URL, &about.Site, &about.Title, &about.Channel,
		&about.ChannelID, &about.Thumbnail, &library, &profile, &show.Subscribed, &show.Paused, &since, &next, &checked, &listed,
		&show.Problem, &show.Unlisted, &show.LoginSite, &skip, &show.Keep.Last, &show.Keep.Days, &show.Keep.Unwatched, &about.Poster, &about.Fanart, &created)
	if err != nil {
		return show, translate(err)
	}
	show.LibraryID, show.ProfileID = library.Int64, profile.Int64
	show.Since, show.NextCheckAt, show.CheckedAt = fromMillis(since), fromMillis(next), fromMillis(checked)
	show.ListedAt, show.CreatedAt = fromMillis(listed), fromMillis(created)
	return show, json.Unmarshal([]byte(skip), &show.Skip)
}

// ---- What is known ----

// Known is what dlish has of a listed video.
type Known struct {
	ItemID int64
	State  model.ItemState
	Open   bool // it has an unfinished download
}

// KnownEntries returns what dlish knows of a listing's videos, by ListingEntry.Key.
func (s *Store) KnownEntries(ctx context.Context, entries []model.ListingEntry) (map[string]Known, error) {
	known, err := knownEntries(ctx, s.db, entries)
	if err != nil {
		return nil, fmt.Errorf("looking for listed videos: %w", err)
	}
	return known, nil
}

func knownEntries(ctx context.Context, q querier, entries []model.ListingEntry) (map[string]Known, error) {
	identities := make([][2]string, len(entries))
	for i, entry := range entries {
		identities[i] = [2]string{entry.Extractor, entry.ID}
	}
	encoded, err := json.Marshal(identities)
	if err != nil {
		return nil, err
	}
	// A video may be known by what its own page calls it, or by what some listing called it. The first
	// wins, so it comes last.
	rows, err := q.QueryContext(ctx, `WITH listed AS (
			SELECT json_extract(value, '$[0]') AS extractor, json_extract(value, '$[1]') AS video_id FROM json_each(?)
		), found AS (
			SELECT 0 AS direct, show_entry.entry_key AS entry_key, show_entry.item_id AS item_id
				FROM listed JOIN show_entry ON show_entry.entry_key = extractor || ' ' || video_id WHERE show_entry.item_id IS NOT NULL
			UNION
			SELECT 1, listed.extractor || ' ' || listed.video_id, item.id
				FROM listed JOIN item ON item.extractor = listed.extractor AND item.video_id = listed.video_id
		)
		SELECT entry_key, item.id, item.state, EXISTS (SELECT 1 FROM job
				WHERE job.item_id = item.id AND job.state IN ('queued', 'running', 'waiting', 'needs_user'))
			FROM found JOIN item ON item.id = found.item_id ORDER BY direct`, string(encoded))
	known := map[string]Known{}
	_, err = collect(rows, err, func(row scanner) (key string, err error) {
		var one Known
		err = row.Scan(&key, &one.ItemID, &one.State, &one.Open)
		known[key] = one
		return key, err
	})
	return known, err
}

// ---- Adding ----

// Entry is a listed video and what to do with it.
type Entry struct {
	model.ListingEntry
	// Wanted queues it, unless dlish already has it or it was removed. Otherwise it is only noted.
	Wanted bool
	// Again queues it even if it was removed, because a person said so.
	Again bool
	// JobSite is what the one-at-a-time limit applies to.
	JobSite string
	// NotBefore leaves it out after all, if its page shows that it is older.
	NotBefore time.Time
	// LeftOut says why the subscription does not want it. Empty if that is not the reason.
	LeftOut LeftOut
}

// LeftOut is why a subscription does not download a video it lists.
type LeftOut string

// The reasons. A video with several has the one that lasts.
const (
	LeftOutMembers LeftOut = "members" // only because it is for paying members, which can change
	LeftOutSkipped LeftOut = "skipped" // it is of another kind that the subscription skips
	LeftOutNoRoom  LeftOut = "no_room" // it is older than all that the subscription keeps
)

// Tally is what became of the wanted entries.
type Tally struct {
	Have    int // dlish has them
	Queued  int // they were in the queue already
	Removed int // deleted, skipped, cancelled or lost before, and staying that way
	Added   []int64
}

// NewShow is a listing to add.
type NewShow struct {
	Listing   model.Listing // its Entries are not used
	Entries   []Entry       // everything listed, in the order to download
	Order     []string      // see placeEntries
	Route     Route
	ProfileID int64
	Subscribe bool
	Since     time.Time // see Show; for subscriptions
	Skip      model.Skip
	Unlisted  bool // see Show
	NextCheck time.Time
}

// AddShow records a listing and queues its wanted entries, all or nothing. A show that is known gets
// the new entries. One that is subscribed stays so, with its settings, unless this subscribes again.
// Videos of a list that is downloaded once were asked for by a person. See Item.Asked.
func (s *Store) AddShow(ctx context.Context, request NewShow) (show Show, tally Tally, err error) {
	about, now := request.Listing, s.now()
	skip, err := toJSON(request.Skip)
	if err != nil {
		return show, tally, err
	}
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		var next, checked any
		if request.Subscribe {
			next, checked = millis(request.NextCheck), now.UnixMilli()
		}
		show, err = scanShow(tx.QueryRowContext(ctx, `INSERT INTO show
			(extractor, source_id, source, url, site, title, channel, channel_id, thumbnail, library_id, profile_id, subscribed, paused,
				since, next_check_at, checked_at, listed_at, problem, unlisted, skip_json, poster, fanart, subscribed_at, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)
			ON CONFLICT (extractor, source_id) DO UPDATE SET url = excluded.url, title = excluded.title, channel = excluded.channel,
				thumbnail = excluded.thumbnail, library_id = excluded.library_id, profile_id = excluded.profile_id,
				subscribed = excluded.subscribed, paused = 0, since = excluded.since, next_check_at = excluded.next_check_at,
				checked_at = excluded.checked_at, listed_at = excluded.listed_at, problem = '',
				unlisted = excluded.unlisted, skip_json = excluded.skip_json, poster = excluded.poster, fanart = excluded.fanart,
				keep_last = CASE WHEN show.subscribed = 1 THEN keep_last ELSE 0 END,
				keep_days = CASE WHEN show.subscribed = 1 THEN keep_days ELSE 0 END,
				delete_unwatched = CASE WHEN show.subscribed = 1 THEN delete_unwatched ELSE 0 END,
				subscribed_at = CASE WHEN show.subscribed = 1 THEN subscribed_at ELSE excluded.subscribed_at END
				WHERE excluded.subscribed = 1 OR show.subscribed = 0
			RETURNING `+showColumns,
			about.Extractor, about.SourceID(), about.Source, about.URL, about.Site, about.Title, about.Channel, about.ChannelID, about.Thumbnail,
			nullID(request.Route.LibraryID), nullID(request.ProfileID), request.Subscribe, millis(request.Since), next, checked, checked,
			request.Unlisted, skip, about.Poster, about.Fanart, checked, now.UnixMilli()))
		if errors.Is(err, ErrNotFound) { // subscribed, and left as it is
			show, err = scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE extractor = ? AND source_id = ?",
				about.Extractor, about.SourceID()))
		}
		if err != nil {
			return err
		}
		// Its own files stay if it was about to be deleted.
		if _, err := tx.ExecContext(ctx, `DELETE FROM deletion_show WHERE (library_id, series_key) IN
			(SELECT library_id, series_key FROM item WHERE show_id = ? AND library_id IS NOT NULL AND series_key IS NOT NULL)`, show.ID); err != nil {
			return err
		}
		if request.Subscribe { // what an earlier choice left out is not what this one does
			if _, err := tx.ExecContext(ctx, "UPDATE show_entry SET left_out = '', looks = 0, look_at = NULL WHERE show_id = ?", show.ID); err != nil {
				return err
			}
		}
		place, err := placeEntries(ctx, tx, show, request.Order)
		if err != nil {
			return err
		}
		if tally, err = s.addEntries(ctx, tx, show, request.Entries, request.Route, request.ProfileID, PriorityBackfill); err != nil {
			return err
		}
		if !request.Subscribe {
			if err := markAsked(ctx, tx, show.ID, request.Entries); err != nil {
				return err
			}
		}
		return place()
	})
	if err != nil {
		return show, tally, fmt.Errorf("adding %q: %w", about.Title, err)
	}
	return show, tally, nil
}

// addEntries notes entries and queues the wanted ones that dlish does not know.
func (s *Store) addEntries(ctx context.Context, tx *sql.Tx, show Show, entries []Entry, route Route, profileID int64, priority int) (Tally, error) {
	var tally Tally
	listed := make([]model.ListingEntry, len(entries))
	for i, entry := range entries {
		listed[i] = entry.ListingEntry
	}
	known, err := knownEntries(ctx, tx, listed)
	if err != nil {
		return tally, err
	}
	for _, entry := range entries {
		found, isKnown := known[entry.Key()]
		switch {
		case !entry.Wanted:
		case !isKnown:
			if found.ItemID, err = s.addListed(ctx, tx, show, entry, route, profileID, priority); err != nil {
				return tally, fmt.Errorf("%s: %w", entry.Key(), err)
			}
			tally.Added = append(tally.Added, found.ItemID)
		case found.State == model.ItemHave:
			tally.Have++                 // which stays true, also if it was about to be deleted
			if priority == PriorityNew { // a check found it, and nobody asked
				err = noteListed(ctx, tx, found.ItemID)
			} else {
				_, err = takeOff(ctx, tx, found.ItemID)
			}
			if err != nil {
				return tally, err
			}
		case found.Open:
			tally.Queued++
			// Wanted twice, so the wish that lets more in counts. With a NULL, which is no limit, MIN is NULL.
			if _, err := tx.ExecContext(ctx, "UPDATE item SET not_before = MIN(not_before, ?) WHERE id = ?",
				millis(entry.NotBefore), found.ItemID); err != nil {
				return tally, err
			}
		case entry.Again:
			if err := s.bringBack(ctx, tx, show, found.ItemID, entry, route, profileID, priority); err != nil {
				return tally, fmt.Errorf("%s: %w", entry.Key(), err)
			}
			tally.Added = append(tally.Added, found.ItemID)
		default:
			tally.Removed++
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO show_entry (show_id, entry_key, item_id, wanted) VALUES (?, ?, ?, ?)
			ON CONFLICT (show_id, entry_key) DO UPDATE SET item_id = COALESCE(item_id, excluded.item_id), wanted = MAX(wanted, excluded.wanted),
				left_out = CASE WHEN excluded.wanted THEN '' ELSE left_out END`,
			show.ID, entry.Key(), nullID(found.ItemID), entry.Wanted); err != nil {
			return tally, err
		}
		if !entry.Wanted && entry.LeftOut != "" {
			if err := s.noteLeftOut(ctx, tx, show.ID, entry, 0); err != nil {
				return tally, err
			}
		}
	}
	return tally, nil
}

// placeEntries notes how old the videos of a show are among each other, by the order its listing has them
// in. order holds their keys from the newest to the oldest, or nothing if that is unclear. It looks at
// what the show listed so far, so call it before addEntries, and what it returns after.
//
// Only new videos above all the old ones are certainly newer. One that appears further down can be
// anything, and has no place. If a playlist grows at its other end, it runs the other way than thought,
// or was cut short before. Then no place in it is certain any more. A known video that stood above the first
// one still listed is missing here, so nothing tells whether the new ones are newer: it loses its place.
func placeEntries(ctx context.Context, tx *sql.Tx, show Show, order []string) (place func() error, err error) {
	before, err := seenEntries(ctx, tx, show.ID)
	if err != nil {
		return nil, err
	}
	fresh := 0
	for fresh < len(order) && !before[order[fresh]] {
		fresh++
	}
	isUnrelated := fresh == len(order) && len(before) > 0
	growsBelow := fresh < len(order) && !before[order[len(order)-1]]
	return func() error {
		if growsBelow && show.Listing.Source == model.SourcePlaylist {
			_, err := tx.ExecContext(ctx, "UPDATE show_entry SET place = NULL WHERE show_id = ?", show.ID)
			return err
		}
		if isUnrelated || fresh == 0 {
			return nil
		}
		top, first, err := listedPlaces(ctx, tx, show.ID, order[fresh:])
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE show_entry SET place = NULL WHERE show_id = ? AND place > ?", show.ID, first); err != nil {
			return err
		}
		for i, key := range order[:fresh] {
			if _, err := tx.ExecContext(ctx, "UPDATE show_entry SET place = ? WHERE show_id = ? AND entry_key = ?",
				top+int64(fresh-i), show.ID, key); err != nil {
				return err
			}
		}
		return nil
	}, nil
}

// listedPlaces returns the highest place in a show, and that of the first of keys that has one. Without any
// it is 0, which is below all places.
func listedPlaces(ctx context.Context, tx *sql.Tx, showID int64, keys []string) (top, first int64, err error) {
	places := map[string]int64{}
	rows, err := tx.QueryContext(ctx, "SELECT entry_key, place FROM show_entry WHERE show_id = ? AND place IS NOT NULL", showID)
	if _, err := collect(rows, err, func(row scanner) (key string, err error) {
		var place int64
		err = row.Scan(&key, &place)
		places[key], top = place, max(top, place)
		return key, err
	}); err != nil {
		return 0, 0, err
	}
	for _, key := range keys {
		if place, isPlaced := places[key]; isPlaced {
			return top, place, nil
		}
	}
	return top, 0, nil
}

// bringBack queues a video that was deleted, skipped, cancelled or lost, for the show that now wants it. A
// person asked for it, so no limit of the show leaves it out: that would forget that it was ever here.
func (s *Store) bringBack(ctx context.Context, tx *sql.Tx, show Show, itemID int64, entry Entry, route Route, profileID int64, priority int) error {
	if _, err := takeOff(ctx, tx, itemID); err != nil {
		return err
	}
	if err := noteDeletedCopy(ctx, tx, itemID); err != nil {
		return err
	}
	now := s.now().UnixMilli()
	if err := execOne(ctx, tx, `UPDATE item SET state = 'wanted', library_id = ?, rule_id = ?, route_reason = ?, show_id = ?,
			not_before = NULL, asked = 1, updated_at = ? WHERE id = ?`,
		nullID(route.LibraryID), nullID(route.RuleID), route.Reason, show.ID, now, itemID); err != nil {
		return err
	}
	_, err := insertJob(ctx, tx, NewJob{ItemID: itemID, Priority: priority, Site: entry.JobSite, ProfileID: profileID}, now, now)
	return err
}

const (
	// firstLook is how long after a members-only video was left out dlish looks whether it still is one.
	// The wait doubles each time, so a video that stays closed is asked for about ten times in three years.
	firstLook = 24 * time.Hour
	mostLooks = 12 // from here on the wait stays the same
	// looksAtOnce is how many of them one check of a show looks at.
	looksAtOnce = 2
)

// noteLeftOut records why a show does not want an entry, and when to look again if that can change. looks
// is how often dlish has looked at it already.
func (s *Store) noteLeftOut(ctx context.Context, tx *sql.Tx, showID int64, entry Entry, looks int) error {
	var next, encoded any = nil, ""
	if entry.LeftOut == LeftOutMembers {
		next = s.now().Add(firstLook << min(looks, mostLooks)).UnixMilli()
		again := entry
		again.Wanted, again.LeftOut, again.IsMembersOnly = true, "", false // which is what is to be found out
		var err error
		if encoded, err = toJSON(again); err != nil {
			return err
		}
	}
	return execOne(ctx, tx, "UPDATE show_entry SET left_out = ?, looks = ?, look_at = ?, entry_json = ? WHERE show_id = ? AND entry_key = ?",
		entry.LeftOut, looks, next, encoded, showID, entry.Key())
}

// lookAgain returns a few members-only videos that a show left out and whose time to be looked at has come.
func (s *Store) lookAgain(ctx context.Context, tx *sql.Tx, showID int64) ([]Entry, error) {
	rows, err := tx.QueryContext(ctx, `SELECT entry_json FROM show_entry WHERE show_id = ? AND left_out = ? AND item_id IS NULL AND look_at <= ?
		ORDER BY look_at LIMIT ?`, showID, LeftOutMembers, s.now().UnixMilli(), looksAtOnce)
	return collect(rows, err, func(row scanner) (entry Entry, err error) {
		var encoded string
		if err = row.Scan(&encoded); err == nil {
			err = json.Unmarshal([]byte(encoded), &entry)
		}
		return entry, err
	})
}

// markAsked notes that a person asked for the wanted entries.
func markAsked(ctx context.Context, tx *sql.Tx, showID int64, entries []Entry) error {
	for _, entry := range entries {
		if !entry.Wanted {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE item SET asked = 1
			WHERE id = (SELECT item_id FROM show_entry WHERE show_id = ? AND entry_key = ?)`, showID, entry.Key()); err != nil {
			return err
		}
	}
	return nil
}

// addListed creates an item from a listing's few facts, and its job.
func (s *Store) addListed(ctx context.Context, tx *sql.Tx, show Show, entry Entry, route Route, profileID int64, priority int) (int64, error) {
	media := model.Media{Extractor: entry.Extractor, ID: entry.ID, URL: entry.URL, Site: show.Listing.Site, Title: entry.Title,
		Channel: show.Listing.Channel, ChannelID: show.Listing.ChannelID, Duration: entry.Duration, Kind: model.KindVideo,
		IsShort: entry.IsShort, IsMembersOnly: entry.IsMembersOnly, LiveStatus: model.LiveNone, Thumbnail: entry.Thumbnail, Season: entry.Season, Episode: entry.Episode, IsSpecial: entry.IsSpecial}
	if !entry.IsRough {
		media.PublishedAt = entry.PublishedAt
	}
	encoded, err := toJSON(media)
	if err != nil {
		return 0, err
	}
	now := s.now().UnixMilli()
	id, err := insert(ctx, tx, `INSERT INTO item
		(extractor, video_id, title, channel, published_at, live_status, media_json, state, library_id, rule_id, route_reason, show_id,
			detailed, not_before, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, 'wanted', ?, ?, ?, ?, 0, ?, ?, ?)`,
		media.Extractor, media.ID, media.Title, media.Channel, millis(media.PublishedAt), media.LiveStatus, encoded,
		nullID(route.LibraryID), nullID(route.RuleID), route.Reason, show.ID, millis(entry.NotBefore), now, now)
	if err != nil {
		return 0, err
	}
	_, err = insertJob(ctx, tx, NewJob{ItemID: id, Priority: priority, Site: entry.JobSite, ProfileID: profileID}, now, now)
	return id, err
}

// ErrWanted means that a video is wanted after all: someone asked for it, or what it was judged by has
// changed.
var ErrWanted = errors.New("this video is wanted after all")

// Judged is what a decision to leave a video out went by.
type Judged struct {
	NotBefore time.Time // the item's
	Shows     int       // how many want it
	// Why says for each show why it does not want the video after all.
	Why map[int64]LeftOut
	// IsTooOld is set if the video is older than NotBefore. That limit belongs to what was asked for, so
	// it holds for a list that a person downloads once too.
	IsTooOld bool
}

// LeaveOut ends a running job whose video none of its shows want after all. The item goes, because it
// never was more than a line in a listing, and its listings note it as not chosen. If a person asked for
// it, or another show has come to want it since it was judged, that is ErrWanted, and nothing changes.
func (s *Store) LeaveOut(ctx context.Context, job Job, judged Judged) error {
	return s.dropItem(ctx, job, 0, func(tx *sql.Tx, item Item) error {
		var shows int
		if err := tx.QueryRowContext(ctx, "SELECT COUNT(DISTINCT show_id) FROM show_entry WHERE item_id = ? AND wanted = 1", item.ID).Scan(&shows); err != nil {
			return err
		}
		if item.Asked && !judged.IsTooOld || shows != judged.Shows || !item.NotBefore.Equal(judged.NotBefore) {
			return ErrWanted
		}
		return s.noteReasons(ctx, tx, job, item, judged)
	})
}

// noteReasons records why each show leaves out an item that is about to go.
func (s *Store) noteReasons(ctx context.Context, tx *sql.Tx, job Job, item Item, judged Judged) error {
	type line struct {
		showID int64
		key    string
		looks  int
	}
	rows, err := tx.QueryContext(ctx, "SELECT show_id, entry_key, looks FROM show_entry WHERE item_id = ? AND wanted = 1", item.ID)
	lines, err := collect(rows, err, func(row scanner) (one line, err error) {
		err = row.Scan(&one.showID, &one.key, &one.looks)
		return one, err
	})
	if err != nil {
		return err
	}
	for _, one := range lines {
		why := judged.Why[one.showID]
		if why == "" {
			continue
		}
		entry := Entry{ListingEntry: model.ListingEntry{URL: item.Media.URL, Title: item.Media.Title, Duration: item.Media.Duration,
			Thumbnail: item.Media.Thumbnail, PublishedAt: item.Media.PublishedAt, Season: item.Media.Season, Episode: item.Media.Episode,
			IsSpecial: item.Media.IsSpecial, IsShort: item.Media.IsShort}, JobSite: job.Site, NotBefore: item.NotBefore, LeftOut: why}
		entry.Extractor, entry.ID, _ = strings.Cut(one.key, " ") // the listing's name for it
		if err := s.noteLeftOut(ctx, tx, one.showID, entry, one.looks+1); err != nil {
			return err
		}
	}
	return nil
}

// MergeItem ends a running job whose video turned out to be one dlish knows under another identity. The
// item goes, and listings that named it point to the other one.
func (s *Store) MergeItem(ctx context.Context, job Job, known int64) error {
	return s.dropItem(ctx, job, known, func(tx *sql.Tx, item Item) error {
		if item.Detailed {
			return errors.New("its identity is fixed")
		}
		if other, err := getItem(ctx, tx, known); err != nil {
			return err
		} else if other.State == model.ItemHave { // whoever wanted this one wants that one
			if item.Asked {
				_, err = takeOff(ctx, tx, known)
			} else {
				err = noteListed(ctx, tx, known)
			}
			if err != nil {
				return err
			}
		}
		if item.Asked {
			_, err := tx.ExecContext(ctx, "UPDATE item SET asked = 1 WHERE id = ?", known)
			return err
		}
		return nil
	})
}

// dropItem forgets an item that was never filed, and its running job, if check agrees.
func (s *Store) dropItem(ctx context.Context, job Job, instead int64, check func(*sql.Tx, Item) error) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		if err := s.changeLeased(ctx, tx, job, "state = 'cancelled', lease_token = NULL, lease_until = NULL"); err != nil {
			return err
		}
		item, err := getItem(ctx, tx, job.ItemID)
		if err != nil {
			return err
		}
		if err := check(tx, item); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE show_entry SET item_id = ?, wanted = wanted AND ? WHERE item_id = ?",
			nullID(instead), instead != 0, job.ItemID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM job WHERE item_id = ?", job.ItemID); err != nil {
			return err
		}
		return execOne(ctx, tx, `DELETE FROM item WHERE id = ? AND state = 'wanted'
			AND NOT EXISTS (SELECT 1 FROM file WHERE item_id = item.id)`, job.ItemID)
	})
	if err != nil {
		return fmt.Errorf("leaving out item %d: %w", job.ItemID, err)
	}
	return nil
}

// ---- Checking ----

// DueShows returns the subscriptions whose time to look for new videos has come, longest waiting first.
// Nothing is ever planned further ahead than longest, so a later time was set by a wrong clock, and the
// subscription is due.
func (s *Store) DueShows(ctx context.Context, longest time.Duration) ([]Show, error) {
	now := s.now()
	rows, err := s.db.QueryContext(ctx, "SELECT "+showColumns+` FROM show WHERE subscribed = 1 AND paused = 0
		AND (next_check_at <= ? OR next_check_at > ?) ORDER BY next_check_at`, now.UnixMilli(), now.Add(longest).UnixMilli())
	shows, err := collect(rows, err, scanShow)
	if err != nil {
		return nil, fmt.Errorf("looking for subscriptions to check: %w", err)
	}
	return shows, nil
}

// SeenEntries returns the keys of everything a show has listed so far.
func (s *Store) SeenEntries(ctx context.Context, showID int64) (map[string]bool, error) {
	return seenEntries(ctx, s.db, showID)
}

func seenEntries(ctx context.Context, q querier, showID int64) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, "SELECT entry_key FROM show_entry WHERE show_id = ?", showID)
	seen := map[string]bool{}
	_, err = collect(rows, err, func(row scanner) (key string, err error) {
		err = row.Scan(&key)
		seen[key] = true
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("reading what a show listed: %w", err)
	}
	return seen, nil
}

// Check is the result of looking for new videos. One can fail and still have found some.
type Check struct {
	Entries   []Entry  // those not seen before
	Order     []string // of all that was listed; see placeEntries
	Listed    bool     // it read a listing, not only a feed
	Problem   string   // why it failed; empty if it worked
	NeedsUser bool     // notify on the first failure
	// Poster and Fanart are a channel's pictures now, if the listing named any.
	Poster, Fanart string
	Next           time.Time
}

// RecordCheck saves a check and queues what it found, all or nothing. A check that worked also queues a few
// members-only videos left out before, to see whether they still are. If the subscription was paused
// or ended meanwhile it changes nothing.
func (s *Store) RecordCheck(ctx context.Context, showID int64, check Check, route func(Show) Route) (Tally, error) {
	var tally Tally
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		// Read again, as someone may have chosen another library while the site was answering.
		show, err := scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id = ? AND subscribed = 1 AND paused = 0", showID))
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		place, err := placeEntries(ctx, tx, show, check.Order)
		if err != nil {
			return err
		}
		entries := check.Entries
		if check.Problem == "" {
			again, err := s.lookAgain(ctx, tx, showID)
			if err != nil {
				return err
			}
			entries = slices.Concat(entries, again)
		}
		if tally, err = s.addEntries(ctx, tx, show, entries, route(show), show.ProfileID, PriorityNew); err != nil {
			return err
		}
		if err := place(); err != nil {
			return err
		}
		if check.Problem != "" {
			return execOne(ctx, tx, `UPDATE show SET check_alert = (problem<>'' OR ?), problem = ?, next_check_at = ? WHERE id = ?`,
				check.NeedsUser, check.Problem, millis(check.Next), showID)
		}
		now := s.now().UnixMilli()
		return execOne(ctx, tx, `UPDATE show SET problem = '', next_check_at = ?, checked_at = ?, listed_at = CASE WHEN ? THEN ? ELSE listed_at END,
			unlisted = CASE WHEN ? THEN 0 ELSE unlisted END, poster = COALESCE(NULLIF(?, ''), poster), fanart = COALESCE(NULLIF(?, ''), fanart)
			WHERE id = ?`, millis(check.Next), now, check.Listed, now, check.Listed, check.Poster, check.Fanart, showID)
	})
	if err != nil {
		return tally, fmt.Errorf("recording a check of show %d: %w", showID, err)
	}
	return tally, nil
}

// ---- Sites that want a signed-in account ----

// HoldShow keeps a show's downloads from site waiting, except pasted ones.
func (s *Store) HoldShow(ctx context.Context, showID int64, site string) error {
	if err := execOne(ctx, s.db, "UPDATE show SET login_site = ? WHERE id = ?", site, showID); err != nil {
		return fmt.Errorf("holding the downloads of show %d: %w", showID, err)
	}
	return nil
}

// ReleaseShows ends HoldShow for one show, or for every show if showID is zero.
func (s *Store) ReleaseShows(ctx context.Context, showID int64, site string) error {
	if _, err := s.db.ExecContext(ctx, "UPDATE show SET login_site = '' WHERE login_site = ? AND (? = 0 OR id = ?)",
		site, showID, showID); err != nil {
		return fmt.Errorf("releasing downloads from %s: %w", site, err)
	}
	return nil
}

// HeldShows returns the site each held show waits for, by show.
func (s *Store) HeldShows(ctx context.Context) (map[int64]string, error) {
	held := map[int64]string{}
	rows, err := s.db.QueryContext(ctx, "SELECT id, login_site FROM show WHERE login_site <> ''")
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var site string
		err = row.Scan(&id, &site)
		held[id] = site
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("looking for held downloads: %w", err)
	}
	return held, nil
}

// ---- What a person sees and changes ----

// ShowTotals is what dlish has of a show and still has to fetch.
type ShowTotals struct {
	Items, Waiting, Recent int // Recent ones arrived in the last day
	MembersOnly            int // see Job.IsNoted; not in Waiting
	Bytes                  int64
	LeftOut                map[LeftOut]int
}

// GetShow returns one show, subscribed or not.
func (s *Store) GetShow(ctx context.Context, id int64) (Show, error) {
	show, err := scanShow(s.db.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id = ?", id))
	if err != nil {
		return show, fmt.Errorf("reading show %d: %w", id, err)
	}
	return show, nil
}

// FindShow returns the show of a listing, or ErrNotFound.
func (s *Store) FindShow(ctx context.Context, listing model.Listing) (Show, error) {
	show, err := scanShow(s.db.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE extractor = ? AND source_id = ?",
		listing.Extractor, listing.SourceID()))
	if err != nil {
		return show, fmt.Errorf("finding the show %q: %w", listing.Title, err)
	}
	return show, nil
}

// ListSubscriptions returns the subscribed shows by title.
func (s *Store) ListSubscriptions(ctx context.Context) ([]Show, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+showColumns+" FROM show WHERE subscribed = 1 ORDER BY title COLLATE NOCASE, id")
	shows, err := collect(rows, err, scanShow)
	if err != nil {
		return nil, fmt.Errorf("listing subscriptions: %w", err)
	}
	return shows, nil
}

// TotalsByShow counts the videos of every subscription.
func (s *Store) TotalsByShow(ctx context.Context) (map[int64]ShowTotals, error) {
	totals := map[int64]ShowTotals{}
	rows, err := s.db.QueryContext(ctx, `SELECT show_entry.show_id, COUNT(CASE WHEN item.state = 'have' THEN 1 END),
			COUNT(CASE WHEN item.state = 'wanted' AND EXISTS (SELECT 1 FROM job
				WHERE job.item_id = item.id AND job.state IN ('queued', 'running', 'waiting', 'needs_user') AND NOT `+isNoted+`) THEN 1 END),
			COUNT(CASE WHEN EXISTS (SELECT 1 FROM job WHERE job.item_id = item.id AND `+isNoted+`) THEN 1 END),
			COUNT(CASE WHEN item.state = 'have' AND item.updated_at > ? THEN 1 END),
			COALESCE(SUM((SELECT SUM(size) FROM file WHERE file.item_id = item.id AND kind <> 'old')), 0)
		FROM show_entry JOIN show ON show.id = show_entry.show_id AND show.subscribed = 1 JOIN item ON item.id = show_entry.item_id
		GROUP BY show_entry.show_id`, s.now().Add(-24*time.Hour).UnixMilli())
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var total ShowTotals
		err = row.Scan(&id, &total.Items, &total.Waiting, &total.MembersOnly, &total.Recent, &total.Bytes)
		totals[id] = total
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("adding up subscriptions: %w", err)
	}
	rows, err = s.db.QueryContext(ctx, `SELECT show_id, left_out, COUNT(*) FROM show_entry
		WHERE left_out <> '' AND item_id IS NULL GROUP BY show_id, left_out`)
	_, err = collect(rows, err, func(row scanner) (id int64, err error) {
		var why LeftOut
		var number int
		err = row.Scan(&id, &why, &number)
		total := totals[id]
		if total.LeftOut == nil {
			total.LeftOut = map[LeftOut]int{}
		}
		total.LeftOut[why] = number
		totals[id] = total
		return id, err
	})
	if err != nil {
		return nil, fmt.Errorf("counting what subscriptions leave out: %w", err)
	}
	return totals, nil
}

// ChangeSubscription lets change set where a subscription's new videos go, what it leaves out and keeps, and
// whether it is paused. It reads and writes in one transaction, so nothing that someone else has just changed
// is written back. One that is taken up again is checked at once.
func (s *Store) ChangeSubscription(ctx context.Context, id int64, change func(*Show) error) error {
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		show, err := scanShow(tx.QueryRowContext(ctx, "SELECT "+showColumns+" FROM show WHERE id = ? AND subscribed = 1", id))
		if err != nil {
			return translate(err)
		}
		if err := change(&show); err != nil {
			return err
		}
		return s.saveSubscription(ctx, tx, show)
	})
	if err != nil {
		return fmt.Errorf("changing subscription %d: %w", id, err)
	}
	return nil
}

func (s *Store) saveSubscription(ctx context.Context, tx *sql.Tx, show Show) error {
	skip, err := toJSON(show.Skip)
	if err != nil {
		return err
	}
	return execOne(ctx, tx, `UPDATE show SET library_id = ?, profile_id = ?, skip_json = ?, keep_last = ?, keep_days = ?, delete_unwatched = ?,
			next_check_at = CASE WHEN paused = 1 AND ? = 0 THEN ? ELSE next_check_at END, paused = ?
			WHERE id = ? AND subscribed = 1`, nullID(show.LibraryID), nullID(show.ProfileID), skip, show.Keep.Last, show.Keep.Days,
		show.Keep.Unwatched, show.Paused, s.now().UnixMilli(), show.Paused, show.ID)
}

// HurryCheck makes a subscription due now, for a look at its whole listing.
func (s *Store) HurryCheck(ctx context.Context, id int64) error {
	if err := execOne(ctx, s.db, "UPDATE show SET next_check_at = ?, listed_at = NULL WHERE id = ? AND subscribed = 1",
		s.now().UnixMilli(), id); err != nil {
		return fmt.Errorf("hurrying the check of subscription %d: %w", id, err)
	}
	return nil
}

// Unsubscribe ends the checks. Files, videos and what is queued stay.
func (s *Store) Unsubscribe(ctx context.Context, id int64) error {
	if err := execOne(ctx, s.db, "UPDATE show SET subscribed = 0, paused = 0, next_check_at = NULL, problem = '' WHERE id = ? AND subscribed = 1", id); err != nil {
		return fmt.Errorf("unsubscribing from %d: %w", id, err)
	}
	return nil
}
