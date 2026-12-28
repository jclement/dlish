// Applying a plan. Every step is written to a journal before it happens, so after a crash the
// same call picks up where it stopped. The rule for each step: work out from the disk what
// already happened, and if that is not certain, stop without touching anything.
//
// The journal and the library are usually on different disks, and a power cut can take back what one
// of them had not written yet. So the journal is a hint and the library is the truth: staging, which
// may hold the only copy, is deleted only after every file was seen in its place.
package filing

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Journal remembers one job's progress across a crash. The store implements it. Save must be
// durable when it returns, and must fail if the job no longer belongs to the caller.
type Journal interface {
	// Load returns the last saved entry, or nil if there is none.
	Load(ctx context.Context) ([]byte, error)
	Save(ctx context.Context, entry []byte) error
}

// File is something Apply put in the library, or found there already.
type File struct {
	Path   string // relative to the library, with "/"
	Kind   FileKind
	Size   int64
	Shared bool // belongs to the show, not to this video
	Found  bool // dlish did not write it, or someone has changed it since. Remove leaves it alone
	// ModifiedAt is when it was last changed, by the disk's own account. Zero if unknown.
	ModifiedAt time.Time
}

// Result is what Apply did.
type Result struct {
	Files      []File // the video is last
	ShowFolder string
	Rejected   []string // staged files that were not filed, and were deleted with staging
}

// AlreadyFiledError means this same video is already in the library under the same name.
type AlreadyFiledError struct {
	Path  string // the video
	Files []File // everything there that belongs to it, the video last
}

func (e *AlreadyFiledError) Error() string { return "this video is already filed at " + e.Path }

// journalEntry is what Journal stores. Step is the move that may have started: earlier ones are
// finished, later ones are untouched.
type journalEntry struct {
	Pending    bool     `json:"pending,omitempty"`
	Undo       bool     `json:"undo,omitempty"`
	LibraryID  int64    `json:"library_id"`
	Staging    string   `json:"staging"`
	ShowFolder string   `json:"show_folder,omitempty"`
	Moves      []Move   `json:"moves"`
	Rejected   []string `json:"rejected,omitempty"`
	Step       int      `json:"step"`
}

// Apply files what a job downloaded. Call it again with the same arguments after any failure or
// crash: it continues, and returns the same result once done. The caller deletes the journal
// entry when it has recorded the result.
//
// media.info.json is filed as it is. The download engine must already have removed cookies,
// headers and signed URLs from it.
func Apply(ctx context.Context, job int64, req Request, journal Journal) (Result, error) {
	root, err := openLibrary(req.Library)
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = root.Close() }()
	return newFiler(root, journal).apply(ctx, job, req)
}

// filer carries one Apply call. Tests can imitate disks with no links or unreliable file
// numbers, see what was flushed when, and interrupt any step.
type filer struct {
	root        *os.Root
	journal     Journal
	writeMarker func(*os.File, string) (int, error)
	link        func(from, to string) error
	sameFile    SameFile
	flush       func(name string) error // writes a file or folder to the disk itself
	checkpoint  func(name string) error
}

func newFiler(root *os.Root, journal Journal) *filer {
	f := &filer{root: root, journal: journal, link: root.Link, writeMarker: (*os.File).WriteString, sameFile: os.SameFile, checkpoint: func(string) error { return nil }}
	f.flush = f.sync
	return f
}

func (f *filer) apply(ctx context.Context, job int64, req Request) (Result, error) {
	entry, resumed, err := f.load(ctx, req.Library)
	if err != nil {
		return Result{}, err
	}
	if !resumed {
		if entry, err = f.prepare(stagingDir(job, req.Media), req); err != nil {
			return Result{}, err
		}
	}
	return f.carryOut(ctx, entry, resumed)
}

// carryOut does the moves of an entry that are not done yet, then deletes staging.
func (f *filer) carryOut(ctx context.Context, entry journalEntry, resumed bool) (Result, error) {
	// Journal a different marker for every destination before trying it.
	// Give it a different length from the download so it cannot pass a size check.
	for i := range entry.Moves {
		m := &entry.Moves[i]
		if m.Claim == "" {
			// Before markers, only the interrupted step could have left
			// an empty claim. KeepExisting may have found one instead.
			m.Free = resumed && i == entry.Step && !m.KeepExisting
			m.Claim = "dlish-" + rand.Text()
			if int64(len(m.Claim)) == m.Size {
				m.Claim += "."
			}
		}
	}
	first := entry.Step
	for ; entry.Step < len(entry.Moves); entry.Step++ {
		if !resumed || entry.Step != first {
			m := &entry.Moves[entry.Step]
			m.Free = f.isGone(m.To)
		}
		if err := f.save(ctx, entry); err != nil {
			return Result{}, err
		}
		mayHaveBegun := resumed && entry.Step == first
		if err := f.place(entry.Staging, &entry.Moves[entry.Step], mayHaveBegun); err != nil {
			return Result{}, fmt.Errorf("filing %s: %w", entry.Moves[entry.Step].To, err)
		}
	}
	if err := f.save(ctx, entry); err != nil {
		return Result{}, err
	}
	allThere, err := f.confirmAll(ctx, &entry, first)
	if err != nil {
		return Result{}, err
	}
	if allThere {
		if err := f.root.RemoveAll(entry.Staging); err != nil {
			return Result{}, fmt.Errorf("deleting staging folder: %w", err)
		}
	}
	return entry.result(), f.checkpoint("cleaned")
}

// confirmAll looks at every destination before staging may go, and moves again what a power cut took
// back. It fails if the video is not in the library.
//
// A sidecar can have been changed by a person or a media server, or deleted with no copy left in
// staging. That is no reason to fail the job for ever, so what is there counts, a deleted one is left
// out of the result, and allThere is false: staging then stays, at the cost of a small folder.
func (f *filer) confirmAll(ctx context.Context, entry *journalEntry, first int) (allThere bool, err error) {
	allThere = true
	present := entry.Moves[:0:0]
	changed := false
	for i, move := range entry.Moves {
		info, err := f.root.Lstat(move.To)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("checking %s: %w", move.To, err)
		}
		isGone := f.isGone(path.Join(entry.Staging, move.From))
		claim := err == nil && f.isClaim(move, info, !isGone)
		inPlace := err == nil && info.Mode().IsRegular() && info.Size() == move.Size && !claim
		if err == nil && move.KeepExisting && !claim {
			inPlace = true
			if move.Found {
				move.Size = info.Size()
			}
		}
		isRewritten := err == nil && info.Mode().IsRegular() && !claim
		if !inPlace && move.Kind != FileMedia && (isGone || isRewritten) {
			allThere = false
			if err == nil {
				move.Size, move.Found = info.Size(), true
				present = append(present, move)
			}
			continue
		}
		// A power cut can restore the staging name of a finished move. Size alone
		// cannot tell us that the destination is ours, or even the same download.
		if !inPlace || i < first && !isGone && (!move.Found || move.Kind == FileMedia) {
			wasFound := move.Found
			if err := f.place(entry.Staging, &move, true); err != nil {
				if move.Kind == FileMedia || !errors.Is(err, ErrCollision) {
					return false, fmt.Errorf("filing %s again: %w", move.To, err)
				}
				move.Found, allThere = true, false
			}
			changed = changed || move.Found != wasFound
		}
		present = append(present, move)
	}
	for i, move := range present {
		// The time in staging will not do, as some network shares round it on the way.
		info, err := f.root.Lstat(move.To)
		if err != nil {
			return false, fmt.Errorf("checking %s: %w", move.To, err)
		}
		present[i].modified = info.ModTime()
	}
	entry.Moves = present
	if allThere && changed {
		// The next restart must see Found even after staging has gone.
		return true, f.save(ctx, *entry)
	}
	return allThere, nil
}

func (e journalEntry) result() Result {
	result := Result{ShowFolder: e.ShowFolder, Rejected: e.Rejected}
	for _, move := range e.Moves {
		result.Files = append(result.Files, File{Path: move.To, Kind: move.Kind, Size: move.Size, Shared: move.Shared, Found: move.Found,
			ModifiedAt: move.modified})
	}
	return result
}

func (f *filer) load(ctx context.Context, library model.Library) (entry journalEntry, found bool, err error) {
	saved, err := f.journal.Load(ctx)
	if err != nil {
		return entry, false, fmt.Errorf("reading filing journal: %w", err)
	}
	if saved == nil {
		return entry, false, nil
	}
	if err := json.Unmarshal(saved, &entry); err != nil {
		return entry, false, fmt.Errorf("decoding filing journal: %w", err)
	}
	if entry.LibraryID != library.ID {
		return entry, false, errors.New("this job began filing in another library and must be finished there")
	}
	return entry, true, nil
}

func (f *filer) save(ctx context.Context, entry journalEntry) error {
	encoded, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("encoding filing journal: %w", err)
	}
	if err := f.checkpoint("before journal"); err != nil {
		return err
	}
	if err := f.journal.Save(ctx, encoded); err != nil {
		return fmt.Errorf("writing filing journal: %w", err)
	}
	return f.checkpoint("after journal")
}

// ---- Preparing ----

// prepare fixes the plan to what is really on disk and writes the NFO files into staging. It
// changes nothing outside staging, so repeating it after a crash is harmless.
func (f *filer) prepare(staging string, req Request) (journalEntry, error) {
	names, rejected, err := f.listStaging(staging)
	if err != nil {
		return journalEntry{}, err
	}
	plan, err := f.findFreeName(req, names)
	if err != nil {
		return journalEntry{}, err
	}
	for i := range plan.Moves {
		move := &plan.Moves[i]
		staged := path.Join(staging, move.From)
		if move.content != nil {
			if err := f.root.Remove(staged); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return journalEntry{}, fmt.Errorf("replacing staged %s: %w", move.From, err)
			}
			if err := writeNew(f.root, staged, move.content); err != nil {
				return journalEntry{}, fmt.Errorf("writing %s: %w", move.From, err)
			}
		}
		info, err := f.root.Lstat(staged)
		if err != nil {
			return journalEntry{}, fmt.Errorf("reading staged file: %w", err)
		}
		if move.Size = info.Size(); move.Size == 0 && move.Kind == FileMedia {
			return journalEntry{}, errors.New("the downloaded file is empty")
		}
	}
	return journalEntry{LibraryID: req.Library.ID, Staging: staging, ShowFolder: plan.ShowFolder,
		Moves: plan.Moves, Rejected: append(rejected, plan.Rejected...)}, f.checkpoint("prepared")
}

// listStaging returns the ordinary files in staging. Everything else, symlinks above all, is
// rejected here and so can never be moved.
func (f *filer) listStaging(staging string) (names, rejected []string, err error) {
	entries, err := f.readDir(staging)
	if err != nil {
		return nil, nil, fmt.Errorf("reading staging folder: %w", err)
	}
	names = []string{} // not nil: that would mean "assume the usual files"
	for _, entry := range entries {
		if entry.Type().IsRegular() {
			names = append(names, entry.Name())
		} else {
			rejected = append(rejected, entry.Name())
		}
	}
	return names, rejected, nil
}

func (f *filer) readDir(name string) ([]fs.DirEntry, error) {
	dir, err := f.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return dir.ReadDir(-1)
}

// findFreeName plans, looks at the library, and plans again with the site and then a hash in the
// name while another video is in the way.
func (f *filer) findFreeName(req Request, staged []string) (Plan, error) {
	site := firstOf(req.Media.Site, req.Media.Extractor)
	for _, note := range []string{"", site, site + " " + shortHash(req.Media.Extractor+"\x00"+req.Media.ID)} {
		plan, err := newPlan(req, staged, note)
		if err != nil {
			return Plan{}, err
		}
		if err := f.useExistingFolders(&plan); err != nil {
			return Plan{}, err
		}
		free, err := f.isFree(&plan, req.Media)
		if err != nil || free {
			return plan, err
		}
	}
	return Plan{}, ErrCollision
}

// useExistingFolders changes each folder in the plan to the spelling already on disk. Two folders
// that differ only in case would be one folder to a Windows client.
func (f *filer) useExistingFolders(plan *Plan) error {
	resolved := map[string]string{}
	for i := range plan.Moves {
		folder, file := path.Split(plan.Moves[i].To)
		folder = strings.TrimSuffix(folder, "/")
		if _, done := resolved[folder]; !done {
			actual, err := f.existingFolder(folder)
			if err != nil {
				return err
			}
			resolved[folder] = actual
		}
		plan.Moves[i].To = path.Join(resolved[folder], file)
	}
	if plan.ShowFolder != "" {
		plan.ShowFolder, _, _ = strings.Cut(plan.MediaPath(), "/")
	}
	return nil
}

func (f *filer) existingFolder(folder string) (string, error) {
	actual := ""
	if folder == "" {
		return "", nil
	}
	for _, segment := range strings.Split(folder, "/") {
		entries, err := f.readDir(firstOf(actual, "."))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("reading library folder: %w", err)
		}
		if !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return e.Name() == segment }) {
			for _, entry := range entries {
				if entry.IsDir() && foldKey(entry.Name()) == foldKey(segment) {
					segment = entry.Name()
					break
				}
			}
		}
		actual = path.Join(actual, segment)
	}
	return actual, nil
}

// isFree reports whether the video can have its planned name. Anything called "<name>.*" is in
// the way, whatever its type, because Jellyfin would treat the files as one item.
//
// If those files belong to this same video, there are two cases. With the video present there is
// nothing to do, an *AlreadyFiledError. With only sidecars left, the video returns beside them.
func (f *filer) isFree(plan *Plan, media model.Media) (bool, error) {
	folder, file := path.Split(plan.MediaPath())
	base, _, _ := cutLast(file, ".")
	entries, err := f.readDir(path.Join(folder, "."))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading library folder: %w", err)
	}
	var existing []string
	for _, entry := range entries {
		if strings.HasPrefix(foldKey(entry.Name()), foldKey(base)+".") {
			existing = append(existing, entry.Name())
		}
	}
	if len(existing) == 0 {
		return true, nil
	}
	if !f.sameVideo(folder, existing, media) {
		return false, nil
	}
	for _, name := range existing {
		if _, extension, _ := cutLast(name, "."); !slices.Contains(mediaExtensions, strings.ToLower(extension)) {
			continue
		}
		// The caller drops the download for this file, so it must really be a video, and stay one.
		video := path.Join(folder, name)
		if info, err := f.root.Lstat(video); err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return false, nil
		}
		f.flushPlaced(video)
		return false, &AlreadyFiledError{Path: video, Files: f.describe(folder, base, existing)}
	}
	for i := range plan.Moves {
		if plan.Moves[i].Kind != FileMedia {
			plan.Moves[i].KeepExisting = true
		}
	}
	return true, nil
}

// describe lists files already in the library whose names begin with base.
func (f *filer) describe(folder, base string, names []string) []File {
	var files []File
	for _, name := range names {
		if len(name) < len(base) {
			continue // the names match only after folding, which can change their length
		}
		suffix := name[len(base):]
		kind, _, known := identify(strings.TrimSuffix(stagedPrefix, ".") + suffix)
		if suffix == ".nfo" {
			kind, known = FileNFO, true
		}
		info, err := f.root.Lstat(path.Join(folder, name))
		if !known || err != nil || !info.Mode().IsRegular() {
			continue
		}
		files = append(files, File{Path: path.Join(folder, name), Kind: kind, Size: info.Size(), Found: true, ModifiedAt: info.ModTime()})
	}
	slices.SortStableFunc(files, func(a, b File) int {
		return boolToInt(a.Kind == FileMedia) - boolToInt(b.Kind == FileMedia)
	})
	return files
}

// maxInfoBytes bounds how much of an info.json is read. Real ones are a few megabytes at most.
const maxInfoBytes = 64 << 20

// sameVideo reads the info.json among names. Without a readable one the answer is no, which costs
// a longer file name and never a file.
func (f *filer) sameVideo(folder string, names []string, media model.Media) bool {
	for _, name := range names {
		if !strings.HasSuffix(strings.ToLower(name), ".info.json") {
			continue
		}
		file, err := f.root.Open(path.Join(folder, name))
		if err != nil {
			return false
		}
		defer func() { _ = file.Close() }()
		var info struct {
			ID           string `json:"id"`
			ExtractorKey string `json:"extractor_key"`
			Page         string `json:"webpage_url"`
		}
		err = json.NewDecoder(io.LimitReader(file, maxInfoBytes)).Decode(&info)
		return err == nil && model.VideoID(info.ExtractorKey, info.ID, info.Page) == media.ID && strings.EqualFold(info.ExtractorKey, media.Extractor)
	}
	return false
}

// ---- Moving ----

// place moves one staged file to its destination without ever replacing another file. mayHaveBegun
// is true only for the step a crash interrupted.
func (f *filer) place(staging string, move *Move, mayHaveBegun bool) error {
	from := path.Join(staging, move.From)
	if folder := path.Dir(move.To); folder != "." {
		if err := f.folders(folder); err != nil {
			return fmt.Errorf("creating folder: %w", err)
		}
	}
	staged, err := f.root.Lstat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return f.confirmPlaced(move, mayHaveBegun)
	}
	if err != nil {
		return fmt.Errorf("reading staged file: %w", err)
	}
	if !staged.Mode().IsRegular() || staged.Size() != move.Size {
		return errors.New("the staged file changed while it was being filed")
	}
	existing, err := f.root.Lstat(move.To)
	if err == nil {
		return f.settle(from, move, staged, existing, mayHaveBegun)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("reading destination: %w", err)
	}
	return f.moveInto(from, move)
}

// confirmPlaced handles a staged file that is gone: right if the interrupted step had moved it.
func (f *filer) confirmPlaced(move *Move, mayHaveBegun bool) error {
	info, err := f.root.Lstat(move.To)
	if err == nil && mayHaveBegun && info.Mode().IsRegular() && info.Size() == move.Size {
		return nil
	}
	if err == nil && move.KeepExisting {
		move.Found = true
		return nil
	}
	return errors.New("the staged file disappeared before it was filed")
}

// settle decides what a file already at the destination means.
func (f *filer) settle(from string, move *Move, staged, existing fs.FileInfo, mayHaveBegun bool) error {
	if existing.Mode().IsRegular() {
		if mayHaveBegun && f.isClaim(*move, existing, true) {
			return f.rename(from, move.To)
		}
		if mayHaveBegun && f.sameFile(staged, existing) {
			return f.removeStaged(from, move.To)
		}
		// A share may hide a hard link. Equal contents let us finish, but cannot prove
		// who wrote the file. Keep staging until Found is safe in the journal.
		if equal, err := f.equalContents(from, move.To, staged, existing); err != nil {
			return err
		} else if equal {
			move.Found = true
			f.flushPlaced(move.To)
			return nil
		}
	}
	if move.KeepExisting {
		move.Found = true
		return nil // the staged copy goes when staging does
	}
	return ErrCollision
}

// moveInto moves a file to a free name. rename(2) silently replaces whatever is there, so a hard
// link comes first: creating one fails if the name is taken, with no gap for a race.
func (f *filer) moveInto(from string, move *Move) error {
	if err := f.flush(from); err != nil {
		return fmt.Errorf("flushing the download to disk: %w", err)
	}
	err := f.link(from, move.To)
	if err == nil {
		if err := f.checkpoint("linked"); err != nil {
			return err
		}
		return f.removeStaged(from, move.To)
	}
	if errors.Is(err, fs.ErrExist) {
		return f.lostRace(move)
	}

	// Many SMB shares and FAT disks have no hard links. Claim the name with a marker, which
	// also fails if it is taken, then rename over our own claim.
	file, err := f.root.OpenFile(move.To, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if errors.Is(err, fs.ErrExist) {
		return f.lostRace(move)
	}
	if err != nil {
		return fmt.Errorf("creating the destination: %w", err)
	}
	_, err = f.writeMarker(file, move.Claim)
	if err = errors.Join(err, file.Close()); err != nil {
		// Remove only what our exclusive create left behind.
		if info, e := f.root.Lstat(move.To); e == nil && f.isClaim(*move, info, true) {
			err = errors.Join(err, f.root.Remove(move.To))
		}
		return fmt.Errorf("writing the claim: %w", err)
	}
	if err := f.checkpoint("claimed"); err != nil {
		return err
	}
	info, err := f.root.Lstat(move.To)
	if err != nil || !f.isClaim(*move, info, false) {
		return ErrCollision
	}
	return f.rename(from, move.To)
}

// Only recovery can accept a short write, and only if the journal
// says the name was free. A normal rename needs the entire marker.
func (f *filer) isClaim(move Move, info fs.FileInfo, partial bool) bool {
	partial = partial && move.Free && !move.Found && move.Size > 0
	if move.Claim == "" || !info.Mode().IsRegular() || info.Size() > int64(len(move.Claim)) || !partial && info.Size() != int64(len(move.Claim)) {
		return false
	}
	file, err := f.root.Open(move.To)
	if err != nil {
		return false
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	return err == nil && int64(len(data)) == info.Size() && (string(data) == move.Claim ||
		partial && (strings.HasPrefix(move.Claim, string(data)) || len(bytes.Trim(data, "\x00")) == 0))
}

// lostRace handles a file that appeared between looking and moving, such as another episode of the
// same show writing the shared tvshow.nfo.
func (f *filer) lostRace(move *Move) error {
	if move.KeepExisting {
		move.Found = true
		return nil
	}
	return ErrCollision
}

// rename moves a staged file over our own verified claim. Never call it for anything else.
func (f *filer) rename(from, to string) error {
	if err := f.root.Rename(from, to); err != nil {
		return fmt.Errorf("moving into the library: %w", err)
	}
	f.flushPlaced(to)
	return f.checkpoint("renamed")
}

// removeStaged drops the staging name of a file, once its name in the library is on the disk.
func (f *filer) removeStaged(from, to string) error {
	f.flushPlaced(to)
	if err := f.root.Remove(from); err != nil {
		return fmt.Errorf("removing staged file: %w", err)
	}
	return f.checkpoint("unlinked")
}

func (f *filer) sync(name string) error {
	file, err := f.root.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

// flushPlaced makes a file in the library durable, with every folder above it, since each may be
// new. Many network filesystems refuse to flush a folder and there is nothing better to do then, so
// errors are ignored. That is one reason for confirmAll.
func (f *filer) flushPlaced(name string) {
	_ = f.flush(name)
	for name != "." {
		name = path.Dir(name)
		_ = f.flush(name)
	}
}

func (f *filer) equalContents(a, b string, aInfo, bInfo fs.FileInfo) (bool, error) {
	if aInfo.Size() != bInfo.Size() {
		return false, nil
	}
	fileA, err := f.root.Open(a)
	if err != nil {
		return false, fmt.Errorf("comparing with the existing file: %w", err)
	}
	defer func() { _ = fileA.Close() }()
	fileB, err := f.root.Open(b)
	if err != nil {
		return false, fmt.Errorf("comparing with the existing file: %w", err)
	}
	defer func() { _ = fileB.Close() }()
	// Both names can be cut short together if they are links to one file.
	var read int64
	bufferA, bufferB := make([]byte, 1<<20), make([]byte, 1<<20)
	for {
		countA, errA := io.ReadFull(fileA, bufferA)
		countB, errB := io.ReadFull(fileB, bufferB)
		if !bytes.Equal(bufferA[:countA], bufferB[:countB]) {
			return false, nil
		}
		read += int64(countA)
		if (errA == io.EOF || errA == io.ErrUnexpectedEOF) && errA == errB {
			if read != aInfo.Size() {
				return false, errors.New("the file changed while it was being compared")
			}
			return true, nil
		}
		if err := errors.Join(errA, errB); err != nil {
			return false, fmt.Errorf("comparing with the existing file: %w", err)
		}
	}
}

// ---- Undoing ----

// ErrFiled means the video itself is in the library, so the job must be finished and not undone.
var ErrFiled = errors.New("the video is already in the library, so this can only be finished. Try again")

// Undo takes back what an unfinished Apply or AddSubtitles put in the library, then deletes its staging folder.
// Call it only while no worker holds the job. It removes a file only when it is certain that this
// job placed it and that it is unchanged; whatever is shared or in doubt stays. Without a journal
// entry nothing was moved, and it does nothing.
func Undo(ctx context.Context, library model.Library, journal Journal) error {
	root, err := openLibrary(library)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	return newFiler(root, journal).undo(ctx, library)
}

func (f *filer) undo(ctx context.Context, library model.Library) error {
	entry, begun, err := f.load(ctx, library)
	if err != nil || !begun {
		return err
	}
	last := len(entry.Moves) - 1
	video := entry.Moves[last]
	// The journal alone does not prove it: a power cut may have taken the video out again.
	placed, err := f.root.Lstat(video.To)
	isPlaced := err == nil && video.Kind == FileMedia && placed.Mode().IsRegular() && placed.Size() == video.Size
	if isPlaced && entry.Step >= last {
		from := path.Join(entry.Staging, video.From)
		staged, err := f.root.Lstat(from)
		if errors.Is(err, fs.ErrNotExist) {
			return ErrFiled
		}
		if err != nil {
			return err
		}
		// If we cannot prove the link, undo would leave the video without a record.
		// Let filing finish with it marked as found instead.
		if f.sameFile(staged, placed) {
			if entry.Step > last {
				return ErrFiled
			}
		} else if staged.Mode().IsRegular() {
			if equal, err := f.equalContents(from, video.To, staged, placed); err != nil {
				return err
			} else if equal {
				return ErrFiled
			}
		}
	}
	for step, move := range entry.Moves[:min(entry.Step, last)+1] {
		if !f.placedHere(entry.Staging, move, step < entry.Step) {
			continue
		}
		if err := f.root.Remove(move.To); err != nil {
			return fmt.Errorf("taking back %s: %w", move.To, err)
		}
	}
	if err := f.root.RemoveAll(entry.Staging); err != nil {
		return fmt.Errorf("deleting staging folder: %w", err)
	}
	return nil
}

func (f *filer) isGone(name string) bool {
	_, err := f.root.Lstat(name)
	return errors.Is(err, fs.ErrNotExist)
}

// placedHere reports whether the file at a move's destination is certainly this job's own work.
func (f *filer) placedHere(staging string, move Move, finished bool) bool {
	placed, err := f.root.Lstat(move.To)
	if err != nil || !placed.Mode().IsRegular() {
		return false
	}
	staged, err := f.root.Lstat(path.Join(staging, move.From))
	if err == nil && !finished && move.Claim == "" && !move.KeepExisting && placed.Size() == 0 {
		return true // the interrupted step of a journal from before markers
	}
	if f.isClaim(move, placed, err == nil) {
		return true
	}
	// Added subtitles always keep what exists. Found then says which are not ours.
	if move.Shared || move.Found || move.KeepExisting && move.Kind != FileSubtitle {
		return false
	}
	if err == nil {
		return placed.Size() == move.Size && f.sameFile(staged, placed) // interrupted after linking
	}
	return finished && errors.Is(err, fs.ErrNotExist) && placed.Size() == move.Size
}
