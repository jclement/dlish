package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// A later download replaces the route. Until then this copy cannot count
// towards subscription limits, even if the site lists it later.
const imported = "Imported from disk"

// Import is one answer from a library scan. An archive entry has no files.
type Import struct {
	Library           model.Library
	Media             model.Media
	Files             []File
	Previous          int64
	Replaces          []File
	Checked           []ImportClaim
	Playlist          *model.Listing
	SeriesKey, Folder string
	Season, Episode   int
}

// ImportOne commits one video, including its show and all its files. A second
// scan can finish first, so check the listing identity again under the write lock.
func (s *Store) ImportOne(ctx context.Context, in Import) error {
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
            OR EXISTS(SELECT 1 FROM deletion_item WHERE item_id=?1 AND outcome='')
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
			files, err := listFiles(ctx, tx, old.ItemID)
			if err != nil {
				return err
			}
			if !slices.Equal(files, in.Replaces) {
				return ErrInUse
			}
			if previous.State == model.ItemMissing {
				m = previous.Media
				if previous.SeriesKey != "" && (previous.SeriesKey != in.SeriesKey || in.Folder == "") {
					return ErrInUse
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
		claims, err := importClaims(ctx, tx, in)
		if err != nil {
			return err
		}
		if !slices.Equal(claims, in.Checked) {
			return ErrInUse
		}
		var id int64
		err = tx.QueryRowContext(ctx, `INSERT INTO item(extractor,video_id,title,channel,published_at,live_status,media_json,state,library_id,route_reason,asked,created_at,updated_at,arrived_at)
            VALUES(?,?,?,?,?,?,?,'have',?,?,1,?,?,?)
            ON CONFLICT(extractor,video_id) DO UPDATE SET title=excluded.title,channel=excluded.channel,published_at=excluded.published_at,
            live_status=excluded.live_status,media_json=excluded.media_json,state='have',library_id=excluded.library_id,rule_id=NULL,
            route_reason=excluded.route_reason,asked=1,detailed=1,updated_at=excluded.updated_at,
            arrived_at=excluded.arrived_at,not_before=NULL RETURNING id`, m.Extractor, m.ID, m.Title, m.Channel, millis(m.PublishedAt), m.LiveStatus, data, lib.ID, imported, now, now, now).Scan(&id)
		if err != nil {
			return err
		}
		// Re-linking a missing item grants no rights over the previous paths.
		// In particular replaceFiles would inherit ownership from an earlier download.
		if _, err := tx.ExecContext(ctx, "DELETE FROM file WHERE item_id=?", id); err != nil {
			return err
		}
		for _, f := range in.Files {
			if _, err := tx.ExecContext(ctx, `INSERT INTO file(item_id,library_id,rel_path,kind,size,found,modified_at) VALUES(?,?,?,?,?,1,?)`, id, lib.ID, f.Path, f.Kind, f.Size, millis(f.ModifiedAt)); err != nil {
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
	// Only a listing can say what a subscription wanted or skipped.
	if in.Folder == "" {
		return nil
	}
	if err := execOne(ctx, tx, `INSERT INTO show_folder(library_id,series_key,folder,folder_key) VALUES(?,?,?,?)
 ON CONFLICT(library_id,series_key) DO UPDATE SET folder=excluded.folder WHERE folder=excluded.folder`, in.Library.ID, in.SeriesKey, in.Folder, strings.ToLower(in.Folder)); err != nil {
		return err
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

// ImportClaim includes names that have been promised but may not be in
// file yet. Check the same set again under the write lock after disk reads.
type ImportClaim struct {
	Root, Path, Title string
	Size              int64
}

func (s *Store) ImportClaims(ctx context.Context, in Import) ([]ImportClaim, error) {
	return importClaims(ctx, s.db, in)
}

func importClaims(ctx context.Context, q querier, in Import) ([]ImportClaim, error) {
	data, err := toJSON(in.Files)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `WITH wanted AS (
 SELECT json_extract(value,'$.Size') AS size,lower(? || '/' || json_extract(value,'$.Path')) AS full FROM json_each(?)
 ),
 names(lib,name,title,bytes) AS (
 SELECT f.library_id,f.rel_path,i.title,f.size FROM file f JOIN item i ON i.id=f.item_id
 WHERE f.item_id<>?
 UNION ALL SELECT library_id,rel_path,series_key,size FROM show_file
 UNION ALL SELECT json_extract(CAST(entry AS TEXT),'$.library_id'),json_extract(m.value,'$.to'),i.title,-1
 FROM filing_journal j JOIN job ON job.id=j.job_id JOIN item i ON i.id=job.item_id,json_each(CAST(entry AS TEXT),'$.moves') m
 UNION ALL SELECT target,json_extract(t.value,'$.To'),title,-1 FROM refile,json_each(CAST(plan AS TEXT),'$.Transfers') t WHERE outcome=''
 UNION ALL SELECT source,json_extract(t.value,'$.Source.Path'),title,-1 FROM refile,json_each(CAST(plan AS TEXT),'$.Transfers') t WHERE outcome=''
 ) SELECT library.path,names.name,title,bytes FROM names JOIN library ON library.id=lib WHERE names.name<>''
 AND (bytes=-1 OR bytes IN (SELECT size FROM wanted) OR lower(library.path || '/' || names.name) IN (SELECT full FROM wanted))
 ORDER BY 1,2,3,4`, in.Library.Path, data, in.Previous)
	return collect(rows, err, func(row scanner) (c ImportClaim, err error) {
		err = row.Scan(&c.Root, &c.Path, &c.Title, &c.Size)
		return
	})
}
