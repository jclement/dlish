package store

import (
	"context"
	"database/sql"
	"errors"
	"path"
	"slices"
	"strings"

	"github.com/jclement/dlish/internal/model"
)

// Import is one answer from a library scan. An archive entry has no files.
type Import struct {
	Library           model.Library
	Media             model.Media
	Files             []File
	Previous          int64
	Replaces          []File
	Owners            *ImportOwners
	Playlist          *model.Listing
	SeriesKey, Folder string
	Season, Episode   int
}

// ImportOne commits one video, including its show and all its files. A second
// scan can finish first, so check the listing identity again under the write lock.
func (s *Store) ImportOne(ctx context.Context, in Import) error {
	var id int64
	err := s.inTx(ctx, func(tx *sql.Tx) error {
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
		if err := in.checkOwners(ctx, tx); err != nil {
			return err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO item(extractor,video_id,title,channel,published_at,live_status,media_json,state,library_id,route_reason,asked,created_at,updated_at,arrived_at)
            VALUES(?,?,?,?,?,?,?,'have',?,?,1,?,?,?)
            ON CONFLICT(extractor,video_id) DO UPDATE SET title=excluded.title,channel=excluded.channel,published_at=excluded.published_at,
            live_status=excluded.live_status,media_json=excluded.media_json,state='have',library_id=excluded.library_id,rule_id=NULL,
            route_reason=excluded.route_reason,asked=1,detailed=1,updated_at=excluded.updated_at,
            arrived_at=excluded.arrived_at,not_before=NULL RETURNING id`, m.Extractor, m.ID, m.Title, m.Channel, millis(m.PublishedAt), m.LiveStatus, data, lib.ID, "Imported from disk", now, now, now).Scan(&id)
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
	if err == nil && in.Owners != nil {
		in.Owners.AddImport(in, id)
	}
	return err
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

// ImportOwners lasts for one preview or one agreement. The writer adds
// each successful row so later selections see it under every spelling.
type ImportOwners struct {
	byName   map[string][]ImportClaim
	bySize   map[int64][]ImportClaim
	jobs     string
	lastMove int64
}

type ImportClaim struct {
	Root, Path, Title string
	Size, ItemID      int64
}

// AddImport lets later rows see a video already offered or recorded.
func (o *ImportOwners) AddImport(in Import, id int64) {
	for _, f := range in.Files {
		o.add(ImportClaim{in.Library.Path, f.Path, in.Media.Title, f.Size, id})
	}
}

func (o *ImportOwners) add(c ImportClaim) {
	key := strings.ToLower(path.Join(c.Root, c.Path))
	o.byName[key] = append(o.byName[key], c)
	o.bySize[c.Size] = append(o.bySize[c.Size], c)
}

// Candidates includes pending names regardless of the size promised.
func (o *ImportOwners) Candidates(root string, f File) []ImportClaim {
	names := o.byName[strings.ToLower(path.Join(root, f.Path))]
	claims := slices.Concat(o.bySize[f.Size], o.bySize[-1])
	for _, c := range names {
		if c.Size != f.Size && c.Size >= 0 {
			claims = append(claims, c)
		}
	}
	return claims
}

func (s *Store) ImportOwners(ctx context.Context, root string, files []File) (*ImportOwners, error) {
	o := &ImportOwners{byName: map[string][]ImportClaim{}, bySize: map[int64][]ImportClaim{}}
	sizes, names := map[int64]bool{-1: true}, map[string]bool{}
	for _, f := range files {
		sizes[f.Size] = true
		names[strings.ToLower(path.Join(root, f.Path))] = true
	}
	if len(files) == 0 {
		return o, nil
	}
	rows, err := s.db.QueryContext(ctx, `WITH names(lib,name,title,bytes,item,jobid,seq) AS (
 SELECT f.library_id,f.rel_path,i.title,f.size,i.id,0,0 FROM file f JOIN item i ON i.id=f.item_id
 UNION ALL SELECT library_id,rel_path,series_key,size,0,0,0 FROM show_file
 UNION ALL SELECT json_extract(CAST(entry AS TEXT),'$.library_id'),json_extract(m.value,'$.to'),i.title,-1,0,j.job_id,0
 FROM filing_journal j JOIN job ON job.id=j.job_id JOIN item i ON i.id=job.item_id,json_each(CAST(entry AS TEXT),'$.moves') m
 UNION ALL SELECT target,json_extract(t.value,'$.To'),title,-1,0,0,seq FROM refile,json_each(CAST(plan AS TEXT),'$.Transfers') t WHERE outcome=''
 UNION ALL SELECT source,json_extract(t.value,'$.Source.Path'),title,-1,0,0,seq FROM refile,json_each(CAST(plan AS TEXT),'$.Transfers') t WHERE outcome=''
 ) SELECT library.path,names.name,title,bytes,item,jobid,seq FROM names JOIN library ON library.id=lib WHERE names.name<>''`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type destination struct {
		Job        int64
		Root, Path string
	}
	jobs := []destination{}
	for rows.Next() {
		var c ImportClaim
		var job, seq int64
		if err := rows.Scan(&c.Root, &c.Path, &c.Title, &c.Size, &c.ItemID, &job, &seq); err != nil {
			return nil, err
		}
		if job != 0 {
			jobs = append(jobs, destination{job, c.Root, c.Path})
		}
		o.lastMove = max(o.lastMove, seq)
		if sizes[c.Size] || names[strings.ToLower(path.Join(c.Root, c.Path))] {
			o.add(c)
		}
	}
	o.jobs, _ = toJSON(jobs)
	return o, rows.Err()
}

// A new destination needs another disk check, even for a known job.
// Use the size and path indexes for files recorded since that check.
func (in Import) checkOwners(ctx context.Context, q *sql.Tx) error {
	o := in.Owners
	if o == nil {
		o = &ImportOwners{jobs: "[]"}
	}
	var pending bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT j.job_id,l.path,json_extract(m.value,'$.to') FROM filing_journal j
 JOIN library l ON l.id=json_extract(CAST(j.entry AS TEXT),'$.library_id'),json_each(CAST(j.entry AS TEXT),'$.moves') m
 EXCEPT SELECT json_extract(value,'$.Job'),json_extract(value,'$.Root'),json_extract(value,'$.Path') FROM json_each(?))
 OR EXISTS(SELECT 1 FROM refile WHERE seq>? AND outcome='')`, o.jobs, o.lastMove).Scan(&pending); err != nil {
		return err
	}
	if pending {
		return ErrInUse
	}
	for _, f := range in.Files {
		rows, err := q.QueryContext(ctx, `SELECT l.path,f.rel_path,f.size,f.item_id FROM file f JOIN library l ON l.id=f.library_id
 WHERE (f.size=?1 OR (f.library_id=?2 AND f.rel_path=?3)) AND f.item_id<>?4
 UNION ALL SELECT l.path,f.rel_path,f.size,0 FROM show_file f JOIN library l ON l.id=f.library_id
 WHERE f.size=?1 OR (f.library_id=?2 AND f.rel_path=?3)`, f.Size, in.Library.ID, f.Path, in.Previous)
		if err != nil {
			return err
		}
		for rows.Next() {
			var c ImportClaim
			if err := rows.Scan(&c.Root, &c.Path, &c.Size, &c.ItemID); err != nil {
				_ = rows.Close()
				return err
			}
			known := o.byName[strings.ToLower(path.Join(c.Root, c.Path))]
			if !slices.ContainsFunc(known, func(k ImportClaim) bool {
				return k.ItemID == c.ItemID && k.Size == c.Size && k.Root == c.Root && k.Path == c.Path
			}) {
				_ = rows.Close()
				return ErrInUse
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}
