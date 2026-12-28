package queue

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jclement/dlish/internal/filing"
	"github.com/jclement/dlish/internal/model"
	"github.com/jclement/dlish/internal/store"
	"github.com/jclement/dlish/internal/ytdlp"
)

const maxImportRows = 5000
const maxSidecar = 4 << 20

var archiveSite = regexp.MustCompile(`^[a-z0-9][a-z0-9_.:-]{0,79}$`)
var bracketID = regexp.MustCompile(`\[([^\[\]]+)\]$`)
var subtitleSuffix = regexp.MustCompile(`^\.[a-zA-Z0-9_-]{1,30}$`)
var seasonFolder = regexp.MustCompile(`(?i)^season[ _-]*[0-9]+$`)

type ImportRow struct {
	Record                store.Import
	Path, Source, Problem string
	stamps                []stamp
}

type stamp struct {
	name   string
	info   fs.FileInfo
	digest [32]byte
}

func cleanText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
}

func validID(s string) bool {
	return s != "" && len(s) <= 512 && utf8.ValidString(s) && cleanText(s) == s && !strings.ContainsAny(s, "/\\") && s != "." && s != ".."
}

func ValidFolder(folder string) bool {
	if folder == "" || folder == "." {
		return true
	}
	if !fs.ValidPath(folder) || strings.Contains(folder, "\\") || cleanText(folder) != folder {
		return false
	}
	for part := range strings.SplitSeq(folder, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func ValidSite(site string) bool { return site == "" || archiveSite.MatchString(site) }

// Check every component, including the folder supplied by the person.
// os.Root also confines opens if a name changes between checks.
func archiveStat(root *os.Root, name string) (fs.FileInfo, error) {
	var info fs.FileInfo
	var err error
	at := "."
	for part := range strings.SplitSeq(name, "/") {
		at = path.Join(at, part)
		info, err = root.Lstat(at)
		if err != nil || info.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("cannot read this name")
		}
	}
	return info, nil
}

func readSidecar(lib model.Library, name string) ([]byte, error) {
	f, err := filing.OpenFiled(lib, name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, maxSidecar+1))
	if len(data) > maxSidecar {
		return nil, errors.New("file is too large")
	}
	return data, err
}

type diskName struct {
	name string
	kind filing.FileKind
}

// Read one directory at a time. The file names on disk, never paths in
// metadata, decide what belongs to a video.
func (q *Queue) ScanImport(ctx context.Context, lib model.Library, folder, site string, progress func(int)) ([]ImportRow, error) {
	if !ValidFolder(folder) || !ValidSite(site) {
		return nil, errors.New("choose a folder inside the library and a site such as youtube")
	}
	root, err := filing.OpenArchive(lib)
	if err != nil {
		return nil, errors.New("the library is not available. Check its disk and try again")
	}
	defer func() { _ = root.Close() }()
	folder = cmp.Or(folder, ".")
	if info, err := archiveStat(root, folder); err != nil || !info.IsDir() {
		return nil, errors.New("choose an existing folder inside the library, without links")
	}
	var rows, archives []ImportRow
	dirs := []string{folder}
	budget := 32 << 20
	for len(dirs) > 0 {
		dir := dirs[0]
		dirs = dirs[1:]
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return nil, errors.New("a folder could not be read. Check permissions and try again")
		}
		var videos, companions []diskName
		bases := map[string]int{}
		byBase := map[string][]diskName{}
		for _, e := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := e.Name()
			if strings.HasPrefix(name, ".") || e.Type()&os.ModeSymlink != 0 || !utf8.ValidString(name) || cleanText(name) != name || strings.Contains(name, "\\") {
				continue
			}
			full := path.Join(dir, name)
			if e.IsDir() {
				dirs = append(dirs, full)
				continue
			}
			if !e.Type().IsRegular() {
				continue
			}
			if name == "archive.txt" {
				more := archiveRows(lib, root, full)
				archives = append(archives, more...)
			} else {
				base, kind := filing.ArchiveName(name)
				if kind == filing.FileMedia {
					videos = append(videos, diskName{full, kind})
					bases[base]++
				} else if kind != "" {
					companions = append(companions, diskName{full, kind})
				}
			}
			if len(rows)+len(videos)+len(archives) > maxImportRows {
				return nil, errors.New("choose a smaller folder with at most 5,000 videos and archive entries")
			}
		}
		for _, f := range companions {
			base, _ := filing.ArchiveName(path.Base(f.name))
			if f.kind == filing.FileThumbnail && bases[base] == 0 {
				base = strings.TrimSuffix(base, "-thumb")
			}
			if f.kind == filing.FileSubtitle && bases[base] == 0 {
				for range 3 {
					ext := path.Ext(base)
					if !subtitleSuffix.MatchString(ext) {
						break
					}
					base = strings.TrimSuffix(base, ext)
					if bases[base] > 0 {
						break
					}
				}
			}
			byBase[base] = append(byBase[base], f)
		}
		for _, v := range videos {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			base, _ := filing.ArchiveName(path.Base(v.name))
			r := scanVideo(lib, root, v, byBase[base], site)
			if bases[base] > 1 && len(byBase[base]) > 0 {
				r.Problem = "Several videos share these sidecars."
			}
			m := r.Record.Media
			encoded, _ := json.Marshal(m)
			budget -= len(encoded) + len(r.Path)
			if budget < 0 {
				return nil, errors.New("there is too much metadata. Choose a smaller folder")
			}
			rows = append(rows, r)
			progress(len(rows))
		}
	}
	rows = append(rows, archives...)
	entries := make([]model.ListingEntry, len(rows))
	for i, r := range rows {
		m := r.Record.Media
		entries[i] = model.ListingEntry{Extractor: m.Extractor, ID: m.ID}
	}
	known, err := q.Store.KnownEntries(ctx, entries)
	if err != nil {
		return nil, errors.New("could not check the library records. Try again")
	}
	seen := map[string]bool{}
	for i, e := range entries {
		r := &rows[i]
		if r.Problem != "" {
			continue
		}
		k := known[e.Key()]
		r.Record.Previous = k.ItemID
		switch {
		case k.Open:
			r.Problem = "A download is open."
		case k.ItemID != 0 && (r.Source == "archive.txt" || k.State != model.ItemMissing && k.State != model.ItemIgnored):
			r.Problem = "Already known. This copy will stay where it is."
		case seen[e.Key()]:
			r.Problem = "Another copy is listed above."
		default:
			seen[e.Key()] = true
		}
	}
	return rows, nil
}

func scanVideo(lib model.Library, root *os.Root, video diskName, others []diskName, site string) ImportRow {
	row := ImportRow{Path: video.name, Record: store.Import{Library: lib}}
	var info, nfo model.Media
	var bad string
	for _, f := range append([]diskName{video}, others...) {
		stat, err := archiveStat(root, f.name)
		if err != nil || !stat.Mode().IsRegular() {
			row.Problem = "A file cannot be read."
			return row
		}
		mark := stamp{name: f.name, info: stat}
		row.Record.Files = append(row.Record.Files, store.File{LibraryID: lib.ID, Path: f.name, Kind: string(f.kind), Size: stat.Size(), ModifiedAt: stat.ModTime()})
		if f.kind == filing.FileInfo || f.kind == filing.FileNFO {
			data, err := readSidecar(lib, f.name)
			if err != nil {
				row.Problem = "A sidecar cannot be read or exceeds 4 MB."
				return row
			}
			mark.digest = sha256.Sum256(data)
			if f.kind == filing.FileInfo {
				info, err = ytdlp.ArchivedMedia(data)
				if err != nil {
					bad = "The .info.json file is broken or has no site and ID."
				}
			} else {
				nfo, _ = filing.ReadNFO(data)
			}
		}
		row.stamps = append(row.stamps, mark)
	}
	base := strings.TrimSuffix(path.Base(video.name), path.Ext(video.name))
	m := info
	switch {
	case info.ID != "":
		row.Source = ".info.json"
		if nfo.ID != "" && (nfo.ID != info.ID || nfo.Extractor != info.Extractor) {
			row.Problem = "The NFO and .info.json disagree."
			return row
		}
	case nfo.ID != "":
		m = nfo
		row.Source = "dlish NFO"
	default:
		match := bracketID.FindStringSubmatch(base)
		if match == nil || site == "" {
			row.Problem = cmp.Or(bad, "No site and ID. Use a name ending in [id] and enter its site.")
			return row
		}
		row.Source = "File name"
		row.Record.NameOnly = true
		m = model.Media{Extractor: site, ID: match[1], Title: strings.TrimSpace(strings.TrimSuffix(base, match[0])), LiveStatus: model.LiveNone, Kind: model.KindVideo}
	}
	m.Channel = cmp.Or(m.Channel, nfo.Channel)
	if !archiveSite.MatchString(m.Extractor) || !validID(m.ID) || len(m.Title) > 2048 || len(m.Channel) > 1024 || len(m.Description) > 65536 || len(m.Tags) > 256 || len(m.ChannelID) > 512 {
		row.Problem = "The metadata has an invalid identity or is too long."
		return row
	}
	m.Title = cleanText(cmp.Or(m.Title, base))
	m.Channel = cleanText(m.Channel)
	m.Artist, m.Album, m.Track = cleanText(m.Artist), cleanText(m.Album), cleanText(m.Track)
	m.Description = cleanText(m.Description)
	if !validID(m.ChannelID) {
		m.ChannelID = ""
	}
	if m.Site == "" && m.Extractor == "youtube" {
		m.Site = "youtube.com"
	}
	m.Site = cmp.Or(m.Site, m.Extractor)
	for i, tag := range m.Tags {
		m.Tags[i] = cleanText(tag)
	}
	row.Record.Media = m
	if m.Channel != "" || m.ChannelID != "" {
		row.readSeries(root, nfo)
	}
	return row
}

func (row *ImportRow) readSeries(root *os.Root, nfo model.Media) {
	in := &row.Record
	if in.Library.Layout == model.LayoutShow || nfo.Episode > 0 {
		folder := path.Dir(row.Path)
		if seasonFolder.MatchString(path.Base(folder)) {
			folder = path.Dir(folder)
		}
		if folder != "." {
			in.Folder = folder
		}
		if nfo.Episode > 0 && nfo.Episode <= 999999 && nfo.Season >= 0 && nfo.Season <= 99999 {
			in.Season, in.Episode = nfo.Season, nfo.Episode
			if in.Folder != "" {
				row.readShowID(root, nfo.Channel)
			}
		}
	}
	in.SeriesKey = filing.Request{Media: in.Media, Playlist: in.Playlist}.SeriesKey()
}

func (row *ImportRow) readShowID(root *os.Root, title string) {
	name := path.Join(row.Record.Folder, "tvshow.nfo")
	stat, err := archiveStat(root, name)
	if err != nil || !stat.Mode().IsRegular() {
		return
	}
	data, err := readSidecar(row.Record.Library, name)
	if err != nil {
		return
	}
	if id := filing.ShowIdentity(data, row.Record.Media.Extractor); validID(id) {
		// A playlist can contain episodes from several channels. Its shared
		// identity takes precedence over the individual uploader.
		m := &row.Record.Media
		if m.ChannelID != "" && m.ChannelID != id && title != "" && len(title) <= 1024 {
			extractor := m.Extractor
			if extractor == "youtube" {
				extractor = "youtubetab"
			}
			row.Record.Playlist = &model.Listing{Source: model.SourcePlaylist, ID: id, Title: cleanText(title), Extractor: extractor}
		} else {
			m.ChannelID = id
		}
		row.stamps = append(row.stamps, stamp{name: name, info: stat, digest: sha256.Sum256(data)})
	}
}

func archiveRows(lib model.Library, root *os.Root, name string) []ImportRow {
	info, err := archiveStat(root, name)
	data, readErr := readSidecar(lib, name)
	if err != nil || readErr != nil || !info.Mode().IsRegular() {
		return []ImportRow{{Path: name, Source: "archive.txt", Problem: "Cannot read archive.txt or it exceeds 4 MB."}}
	}
	marks := []stamp{{name: name, info: info, digest: sha256.Sum256(data)}}
	var rows []ImportRow
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		r := ImportRow{Path: name, Source: "archive.txt", stamps: marks, Record: store.Import{Library: lib}}
		if len(fields) != 2 || !archiveSite.MatchString(strings.ToLower(fields[0])) || !validID(fields[1]) {
			r.Problem = "Expected a site and an ID in archive.txt."
		} else {
			key := strings.ToLower(fields[0])
			r.Record.Media = model.Media{Extractor: key, Site: key, ID: fields[1], Title: fields[1], LiveStatus: model.LiveNone, Kind: model.KindVideo}
		}
		rows = append(rows, r)
		if len(rows) > maxImportRows {
			break
		}
	}
	return rows
}

// RecordImport checks exactly the names shown. All disk work precedes the
// database transaction, so a slow share cannot hold a SQLite writer.
func (q *Queue) RecordImport(ctx context.Context, row ImportRow, manage bool) string {
	const changed = "A file changed or disappeared. Scan again."
	in := row.Record
	if row.Problem != "" || len(row.stamps) == 0 {
		return "This entry cannot be imported."
	}
	root, err := filing.OpenArchive(in.Library)
	if err != nil {
		return "The library is unavailable."
	}
	defer func() { _ = root.Close() }()
	for _, mark := range row.stamps {
		if ctx.Err() != nil {
			return "Stopped."
		}
		info, err := archiveStat(root, mark.name)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(mark.info, info) || info.Size() != mark.info.Size() || !info.ModTime().Equal(mark.info.ModTime()) {
			return changed
		}
		if mark.digest != [32]byte{} {
			data, err := readSidecar(in.Library, mark.name)
			if err != nil || sha256.Sum256(data) != mark.digest {
				return changed
			}
		}
	}
	if err := q.Store.ImportOne(ctx, in, manage); err != nil {
		return "The video or a file is already in use, or the records changed. Scan again."
	}
	return ""
}
