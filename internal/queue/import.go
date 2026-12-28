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
	"slices"
	"strings"
	"sync"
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
	verify func() bool
}

func cleanText(s string) string {
	return strings.Clone(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s))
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

// The archive can account for thousands of rows. Hash it once at agreement.
func metadata(lib model.Library, name string, info fs.FileInfo, data []byte) stamp {
	digest := sha256.Sum256(data)
	return stamp{name: name, info: info, verify: sync.OnceValue(func() bool {
		b, err := readSidecar(lib, name)
		return err == nil && sha256.Sum256(b) == digest
	})}
}

var errImportTooLarge = errors.New("there is too much to keep in memory. Choose a smaller folder")

// Charge for directory entries, paths, maps and stamps before retaining
// them. ReadDir without a limit can fill memory before Stop is noticed.
func readNames(ctx context.Context, root *os.Root, dir string, budget *int) ([]fs.DirEntry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var names []fs.DirEntry
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		batch, err := f.ReadDir(128)
		for _, e := range batch {
			*budget -= 1024 + 2*(len(dir)+len(e.Name()))
			if *budget < 0 {
				return nil, errImportTooLarge
			}
		}
		names = append(names, batch...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	slices.SortFunc(names, func(a, b fs.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	return names, nil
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
		entries, err := readNames(ctx, root, dir, &budget)
		if err != nil {
			if errors.Is(err, errImportTooLarge) || ctx.Err() != nil {
				return nil, err
			}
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
				more := archiveRows(ctx, lib, root, full)
				for _, r := range more {
					budget -= 2048 + len(r.Record.Media.ID)*3 + len(full)
				}
				if budget < 0 {
					return nil, errImportTooLarge
				}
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
			if err := ctx.Err(); err != nil {
				return nil, err
			}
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
			r := scanVideo(ctx, lib, root, v, byBase[base], site)
			if bases[base] > 1 && len(byBase[base]) > 0 {
				r.Problem = "Several videos share these sidecars."
			}
			encoded, err := json.Marshal(r.Record)
			if err != nil {
				return nil, errImportTooLarge
			}
			budget -= 2048 + len(encoded) + len(r.Path) + len(r.Record.Media.Tags)*32
			if budget < 0 {
				return nil, errImportTooLarge
			}
			rows = append(rows, r)
			progress(len(rows))
		}
	}
	return q.reviewImport(ctx, lib, append(rows, archives...), budget)
}

func (q *Queue) reviewImport(ctx context.Context, lib model.Library, rows []ImportRow, budget int) ([]ImportRow, error) {
	entries := make([]model.ListingEntry, len(rows))
	for i, r := range rows {
		m := r.Record.Media
		entries[i] = model.ListingEntry{Extractor: m.Extractor, ID: m.ID}
	}
	known, err := q.Store.KnownEntries(ctx, entries)
	if err != nil {
		return nil, errors.New("could not check the library records. Try again")
	}
	owners, err := q.importOwners(ctx, rows)
	checks := filing.ImportChecks{}
	if err != nil {
		return nil, errors.New("could not check file owners. Try again")
	}
	seen := map[string]bool{}
	folders, series := map[string]string{}, map[string]string{}
	for i, e := range entries {
		r := &rows[i]
		if r.Problem != "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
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
			in := &r.Record
			if k.State == model.ItemMissing {
				old, err := q.Store.GetItem(ctx, k.ItemID)
				if err != nil {
					return nil, err
				}
				in.Replaces, err = q.Store.ListFiles(ctx, k.ItemID)
				if err != nil {
					return nil, err
				}
				for _, f := range in.Replaces {
					budget -= 256 + len(f.Path)
				}
				if budget < 0 {
					return nil, errImportTooLarge
				}
				if old.SeriesKey != "" {
					in.SeriesKey = old.SeriesKey
					if in.Folder == "" {
						in.Folder, err = q.Store.ShowFolder(ctx, store.ShowPlace{LibraryID: lib.ID, SeriesKey: old.SeriesKey})
						if err != nil || !filing.SafeShowFolder(in.Folder) {
							r.Problem = "Choose a show folder in this library."
							continue
						}
					}
				}
			}
			if len(in.Files) > 0 {
				r.Problem = q.checkImport(ctx, in, owners, checks)
				budget -= len(r.Problem)
				if budget < 0 {
					return nil, errImportTooLarge
				}
				if r.Problem != "" {
					continue
				}
			}
			if in.Folder != "" {
				key := strings.ToLower(in.Folder)
				folder, err := q.Store.PreviewShowFolder(ctx, lib.ID, in.SeriesKey, []string{in.Folder})
				if err != nil {
					return nil, err
				}
				if folder != in.Folder || folders[key] != "" && folders[key] != in.SeriesKey || series[in.SeriesKey] != "" && series[in.SeriesKey] != in.Folder {
					r.Problem = "This show folder conflicts with another reservation."
					continue
				}
				folders[key], series[in.SeriesKey] = in.SeriesKey, in.Folder
			}

			owners.AddImport(*in, 0)
			seen[e.Key()] = true
		}
	}
	return rows, nil
}

func scanVideo(ctx context.Context, lib model.Library, root *os.Root, video diskName, others []diskName, site string) ImportRow {
	row := ImportRow{Path: video.name, Record: store.Import{Library: lib}}
	var info, nfo model.Media
	var bad string
	for _, f := range append([]diskName{video}, others...) {
		if ctx.Err() != nil {
			return row
		}
		stat, err := archiveStat(root, f.name)
		if err != nil || !stat.Mode().IsRegular() {
			row.Problem = "A file cannot be read."
			return row
		}
		if f.kind == filing.FileMedia && stat.Size() == 0 {
			row.Problem = "The video file is empty."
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
			mark = metadata(lib, f.name, stat, data)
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
		m = model.Media{Extractor: site, ID: match[1], Title: strings.TrimSpace(strings.TrimSuffix(base, match[0])), LiveStatus: model.LiveNone, Kind: model.KindVideo}
	}
	m.Channel = cmp.Or(m.Channel, nfo.Channel)
	if !archiveSite.MatchString(m.Extractor) || !validID(m.ID) || len(m.Title) > 2048 || len(m.Channel) > 1024 || len(m.Description) > 65536 || len(m.Tags) > 256 || len(m.ChannelID) > 512 {
		row.Problem = "The metadata has an invalid identity or is too long."
		return row
	}
	// A trimmed field can still point at megabytes of whitespace.
	m.ID, m.Extractor = strings.Clone(m.ID), strings.Clone(m.Extractor)
	m.ChannelID, m.Site = strings.Clone(m.ChannelID), strings.Clone(m.Site)
	m.URL = strings.Clone(m.URL)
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
		// A nested archive can join the show without choosing a name
		// that future downloads would be unable to use.
		if filing.SafeShowFolder(folder) {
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
		row.stamps = append(row.stamps, metadata(row.Record.Library, name, stat, data))
	}
}

func archiveRows(ctx context.Context, lib model.Library, root *os.Root, name string) []ImportRow {
	info, err := archiveStat(root, name)
	data, readErr := readSidecar(lib, name)
	if err != nil || readErr != nil || !info.Mode().IsRegular() {
		return []ImportRow{{Path: name, Source: "archive.txt", Problem: "Cannot read archive.txt or it exceeds 4 MB."}}
	}
	marks := []stamp{metadata(lib, name, info, data)}
	var rows []ImportRow
	for line := range strings.SplitSeq(string(data), "\n") {
		if ctx.Err() != nil {
			break
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		r := ImportRow{Path: name, Source: "archive.txt", stamps: marks, Record: store.Import{Library: lib}}
		if len(fields) != 2 || !archiveSite.MatchString(strings.ToLower(fields[0])) || !validID(fields[1]) {
			r.Problem = "Expected a site and an ID in archive.txt."
		} else {
			key := strings.Clone(strings.ToLower(fields[0]))
			id := strings.Clone(fields[1])
			r.Record.Media = model.Media{Extractor: key, Site: key, ID: id, Title: id, LiveStatus: model.LiveNone, Kind: model.KindVideo}
		}
		rows = append(rows, r)
		if len(rows) > maxImportRows {
			break
		}
	}
	return rows
}

func (q *Queue) importOwners(ctx context.Context, rows []ImportRow) (*store.ImportOwners, error) {
	var files []store.File
	var root string
	for _, r := range rows {
		if len(r.Record.Files) == 0 || r.Problem != "" {
			continue
		}
		root = r.Record.Library.Path
		files = append(files, r.Record.Files...)
	}
	return q.Store.ImportOwners(ctx, root, files)
}

// Importer takes a fresh view at agreement. Each selected row is checked
// against that view and the rows already committed by this import.
func (q *Queue) Importer(ctx context.Context, rows []ImportRow) func(ImportRow) string {
	owners, err := q.importOwners(ctx, rows)
	checks := filing.ImportChecks{}
	return func(row ImportRow) string {
		for attempt := 0; ; attempt++ {
			if err != nil {
				return "Could not check file owners. Scan again."
			}
			in := row.Record
			if problem := q.verifyImport(ctx, row, &in); problem != "" {
				return problem
			}
			in.Owners = owners
			problem := q.checkImport(ctx, &in, owners, checks)
			if problem == "" {
				saveErr := q.Store.ImportOne(ctx, in)
				if saveErr == nil {
					return ""
				}
				problem = "The video or a file is already in use, or the records changed. Scan again."
				if !errors.Is(saveErr, store.ErrInUse) {
					return problem
				}
			}
			if attempt != 0 || ctx.Err() != nil {
				return problem
			}
			// A download may have started or changed names. Refresh outside
			// the transaction and keep the new view for the remaining rows.
			owners, err = q.importOwners(ctx, rows)
			checks = filing.ImportChecks{}
		}
	}
}

func (q *Queue) verifyImport(ctx context.Context, row ImportRow, in *store.Import) string {
	const changed = "A file changed or disappeared. Scan again."
	if row.Problem != "" || len(row.stamps) == 0 {
		return "This entry cannot be imported."
	}
	root, err := filing.OpenArchive(in.Library)
	if err != nil {
		return "The library is unavailable."
	}
	defer func() { _ = root.Close() }()
	in.Files = slices.Clone(in.Files)
	i := 0
	for _, mark := range row.stamps {
		if ctx.Err() != nil {
			return "Stopped."
		}
		// Omitted sidecars only matter if they supplied metadata.
		recorded := i < len(in.Files) && in.Files[i].Path == mark.name
		if !recorded && mark.verify == nil {
			continue
		}
		info, err := archiveStat(root, mark.name)
		if err != nil || !info.Mode().IsRegular() || !os.SameFile(mark.info, info) || info.Size() != mark.info.Size() {
			return changed
		}
		if delta := info.ModTime().Sub(mark.info.ModTime()); delta != 0 {
			if ok, err := q.moveDisk.ClockCorrection(root, mark.name, delta); err != nil || !ok {
				return changed
			}
		}
		if mark.verify != nil && !mark.verify() {
			return changed
		}
		if recorded {
			in.Files[i].ModifiedAt = info.ModTime()
			i++
		}
	}
	if i != len(in.Files) {
		return changed
	}
	return ""
}

func (q *Queue) checkImport(ctx context.Context, in *store.Import, owners *store.ImportOwners, checks filing.ImportChecks) string {
	kept := make([]store.File, 0, len(in.Files))
	for _, f := range in.Files {
		here := filing.Place{Library: model.Library{Path: in.Library.Path}, Path: f.Path}
		omit := false
		for _, claim := range owners.Candidates(in.Library.Path, f) {
			if in.Previous != 0 && claim.ItemID == in.Previous {
				continue
			}
			other := filing.Place{Library: model.Library{Path: claim.Root}, Path: claim.Path}
			if ctx.Err() != nil {
				return "Stopped."
			}
			if strings.EqualFold(path.Join(claim.Root, claim.Path), path.Join(in.Library.Path, f.Path)) {
				return "A file may already belong to “" + claim.Title + "”."
			}
			if claim.Size >= 0 && claim.Size != f.Size {
				continue
			}
			alias, equal, err := checks.Compare(ctx, q.sameFile, here, other)
			if alias || equal && f.Kind == string(filing.FileMedia) {
				return "A file may already belong to “" + claim.Title + "”."
			}
			if err != nil {
				return "Could not check the files of “" + claim.Title + "”."
			}
			// A library alias would also match the video. We can leave an
			// equal sidecar out because dlish never deletes imported files.
			omit = omit || equal
		}
		if !omit {
			kept = append(kept, f)
		}
	}
	in.Files = kept
	return ""
}
