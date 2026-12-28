package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// Import is one answer from a library scan. An archive entry has no files.
type Import struct {
	Library           model.Library
	Media             model.Media
	Files             []File
	Previous          int64
	NameOnly          bool
	Playlist          *model.Listing
	SeriesKey, Folder string
	Season, Episode   int
}

// ImportOne commits one video, including its show and all its files. A second
// scan can finish first, so check the listing identity again under the write lock.
func (s *Store) ImportOne(ctx context.Context, in Import, manage bool) error {
	return s.inTx(ctx, func(tx *sql.Tx) error {
		lib, err := scanLibrary(tx.QueryRowContext(ctx, "SELECT "+libraryColumns+" FROM library WHERE id=?", in.Library.ID))
		if err != nil {
			return err
		}
		if lib != in.Library {
			return ErrInUse
		}
		m := in.Media
		entry := model.ListingEntry{Extractor: m.Extractor, ID: m.ID}
		known, err := knownEntries(ctx, tx, []model.ListingEntry{entry})
		if err != nil {
			return err
		}
		old := known[entry.Key()]
		if old.ItemID != in.Previous || old.Open || old.ItemID != 0 && (len(in.Files) == 0 || old.State != model.ItemMissing && old.State != model.ItemIgnored) {
			return ErrInUse
		}
		if old.ItemID != 0 {
			var busy bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM refile WHERE item_id=?1 AND outcome='')
            OR EXISTS(SELECT 1 FROM deletion_item WHERE item_id=?1)
            OR EXISTS(SELECT 1 FROM file WHERE item_id=?1 AND kind='old')`, old.ItemID).Scan(&busy); err != nil {
				return err
			}
			if busy {
				return ErrInUse
			}
			previous, err := getItem(ctx, tx, old.ItemID)
			if err != nil {
				return err
			}
			if previous.Media.Extractor != m.Extractor || previous.Media.ID != m.ID {
				return ErrInUse
			}
			if previous.State == model.ItemMissing {
				if in.NameOnly {
					m = previous.Media
				}
				if m.URL == "" {
					m.URL, m.Site = previous.Media.URL, previous.Media.Site
				}
				if m.Channel == "" {
					m.Channel, m.ChannelID = previous.Media.Channel, previous.Media.ChannelID
				}
				if previous.SeriesKey != "" {
					in.SeriesKey = previous.SeriesKey
				}
			}
		}
		data, err := toJSON(m)
		if err != nil {
			return err
		}
		now := s.now().UnixMilli()
		if len(in.Files) == 0 {
			_, err := tx.ExecContext(ctx, `INSERT INTO item(extractor,video_id,title,channel,live_status,media_json,state,route_reason,created_at,updated_at)
            VALUES(?,?,?,'',?,?,'ignored','Already seen in archive.txt',?,?)`, m.Extractor, m.ID, m.Title, m.LiveStatus, data, now, now)
			return err
		}
		var id int64
		err = tx.QueryRowContext(ctx, `INSERT INTO item(extractor,video_id,title,channel,published_at,live_status,media_json,state,library_id,route_reason,asked,created_at,updated_at,arrived_at)
            VALUES(?,?,?,?,?,?,?,'have',?,'Imported from disk',?,?,?,?)
            ON CONFLICT(extractor,video_id) DO UPDATE SET title=excluded.title,channel=excluded.channel,published_at=excluded.published_at,
            live_status=excluded.live_status,media_json=excluded.media_json,state='have',library_id=excluded.library_id,rule_id=NULL,
            route_reason=excluded.route_reason,asked=MAX(item.asked,excluded.asked),detailed=1,updated_at=excluded.updated_at,
            arrived_at=excluded.arrived_at,not_before=NULL RETURNING id`, m.Extractor, m.ID, m.Title, m.Channel, millis(m.PublishedAt), m.LiveStatus, data, lib.ID, !manage, now, now, now).Scan(&id)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM passages_read WHERE item_id=?", id); err != nil {
			return err
		}
		// Re-linking a missing item grants no rights over the previous paths.
		// In particular replaceFiles would inherit ownership from an earlier download.
		if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id=?", id); err != nil {
			return err
		}
		for _, f := range in.Files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO file(item_id,library_id,rel_path,kind,size,found,modified_at) VALUES(?,?,?,?,?,?,?)`, id, lib.ID, f.Path, f.Kind, f.Size, !manage, millis(f.ModifiedAt)); err != nil {
				return translate(err)
			}
		}
		if in.SeriesKey == "" {
			return nil
		}
		return importShow(ctx, tx, in, m, id, now)
	})
}

func importShow(ctx context.Context, tx *sql.Tx, in Import, m model.Media, id, now int64) error {
	// A listing and its videos can have different extractors. In particular
	// yt-dlp calls YouTube channels and playlists YoutubeTab.
	listing := model.Listing{Source: model.SourceChannel, Extractor: m.Extractor, ID: m.ChannelID, Title: m.Channel}
	if in.Playlist != nil {
		listing = *in.Playlist
	}
	if listing.ID == "" {
		listing.ID = in.SeriesKey
	}
	if listing.Extractor == "youtube" {
		listing.Extractor = "youtubetab"
	}
	var show int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM show WHERE id=(SELECT show_id FROM item WHERE id=?1)
 OR (source=?2 AND source_id=?3 AND site=?4)
 ORDER BY id=(SELECT show_id FROM item WHERE id=?1) DESC LIMIT 1`, id, listing.Source, listing.ID, m.Site).Scan(&show)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `INSERT INTO show
 (extractor,source_id,source,url,site,title,channel,channel_id,thumbnail,library_id,subscribed,paused,problem,created_at)
 VALUES(?,?,?,'',?,?,?,?,'',?,0,0,'',?)
 ON CONFLICT(extractor,source_id) DO UPDATE SET id=id RETURNING id`,
			listing.Extractor, listing.ID, listing.Source, m.Site, listing.Title, m.Channel, m.ChannelID, in.Library.ID, now).Scan(&show)
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE item SET show_id=? WHERE id=?", show, id); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO show_entry(show_id,entry_key,item_id,wanted) VALUES(?,?,?,1)
            ON CONFLICT(show_id,entry_key) DO UPDATE SET item_id=excluded.item_id,wanted=1,left_out=''`, show, m.Extractor+" "+m.ID, id); err != nil {
		return err
	}
	if in.Folder == "" && in.Episode == 0 {
		return nil
	}
	if in.Folder != "" {
		if _, err := tx.ExecContext(ctx, `INSERT INTO show_folder(library_id,series_key,folder,folder_key) VALUES(?,?,?,?) ON CONFLICT DO NOTHING`, in.Library.ID, in.SeriesKey, in.Folder, strings.ToLower(in.Folder)); err != nil {
			return err
		}
	}
	if in.Episode > 0 {
		numbering := numberedBySite
		if in.Season >= 1000 && in.Episode >= 10101 {
			numbering = numberedByDate
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO series(series_key,numbering) VALUES(?,?)", in.SeriesKey, numbering); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE item SET series_key=?,season=?,episode=? WHERE id=? AND episode IS NULL", in.SeriesKey, in.Season, in.Episode, id)
		return translate(err)
	}
	return allocateEpisodes(ctx, tx, in.SeriesKey, true, []int64{id}, make([]Item, 1))
}
