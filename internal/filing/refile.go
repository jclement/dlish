// Every rename has two names in the journal before either can change.
package filing

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// Transfer describes one new name. Content is set only for a new or different NFO.
type Transfer struct {
	Source  File
	To      string
	Content []byte
}

// MoveFS has the ordinary disk behaviour at its zero value. Tests can model
// shares with unreliable file numbers, case folding or limited rename support.
type MoveFS struct {
	ShareClock func(int) bool
	Stat       func(*os.Root, string) (fs.FileInfo, error)
	Same       func(fs.FileInfo, fs.FileInfo) bool
	Rename     func(int, string, int, string) error
	SyncDir    func(*os.Root, string) error
}

func (disk MoveFS) stat(root *os.Root, name string) (fs.FileInfo, error) {
	if disk.Stat != nil {
		return disk.Stat(root, name)
	}
	return root.Lstat(name)
}

func (disk MoveFS) unchanged(root *os.Root, file File) error {
	if file.Found || file.ModifiedAt.IsZero() {
		return fmt.Errorf("dlish cannot confirm it wrote %s", file.Path)
	}
	info, err := disk.stat(root, file.Path)
	if err != nil {
		return err
	}
	// An SMB server can correct the client's timestamp shortly after a write.
	// Only ask about the filesystem when the recorded millisecond differs.
	changed := info.ModTime().UnixMilli() != file.ModifiedAt.UnixMilli()
	if changed && info.ModTime().Sub(file.ModifiedAt).Abs() <= sameTime {
		dir, err := root.Open(path.Dir(file.Path))
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		clock := disk.ShareClock
		if clock == nil {
			clock = shareClock
		}
		changed = !clock(int(dir.Fd()))
	}
	if !info.Mode().IsRegular() || info.Size() != file.Size || changed {
		return fmt.Errorf("%s has changed", file.Path)
	}
	return nil
}

// RefilePlan uses the same tokens and metadata as a download. Keep every recorded
// suffix, including languages the current profile would no longer fetch.
func (disk MoveFS) RefilePlan(from model.Library, req Request, files []File, newShow bool) ([]Transfer, error) {
	src, err := openLibrary(from)
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	dst, err := openLibrary(req.Library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dst.Close() }()
	var video string
	for _, file := range files {
		if err := disk.unchanged(src, file); err != nil {
			return nil, err
		}
		if file.Kind == FileMedia {
			if video != "" {
				return nil, ErrCollision
			}
			video = file.Path
		}
	}
	if video == "" {
		return nil, ErrNoMedia
	}
	ext := path.Ext(video)
	plan, err := NewPlan(req, []string{"media" + ext})
	if err != nil {
		return nil, err
	}
	f := newFiler(dst, nil)
	if err = f.useExistingFolders(&plan); err != nil {
		return nil, err
	}
	if from.ID == req.Library.ID && video == plan.MediaPath() {
		return nil, nil
	}
	oldBase := strings.TrimSuffix(video, ext)
	base := strings.TrimSuffix(plan.MediaPath(), ext)
	ours := map[string]bool{}
	if from.ID == req.Library.ID && strings.EqualFold(oldBase, base) {
		for _, file := range files {
			ours[file.Path] = true
		}
	}
	if err = f.vacant(base, ours); err != nil {
		return nil, err
	}
	var transfers []Transfer
	for _, file := range files {
		suffix, ok := strings.CutPrefix(file.Path, oldBase)
		to := base + suffix
		if file.Shared {
			if plan.ShowFolder == "" {
				return nil, errors.New("the new library has no show folder")
			}
			to = path.Join(plan.ShowFolder, path.Base(file.Path))
			if err = f.vacant(strings.TrimSuffix(to, path.Ext(to)), nil); err != nil {
				return nil, err
			}
		} else if !ok || !strings.HasPrefix(suffix, ".") || strings.Contains(suffix, "/") {
			return nil, fmt.Errorf("%s is not beside the video", file.Path)
		}
		transfers = append(transfers, Transfer{Source: file, To: to})
	}
	for _, move := range plan.Moves {
		if move.Kind != FileNFO {
			continue
		}
		i := slices.IndexFunc(transfers, func(t Transfer) bool { return t.To == move.To })
		if i < 0 {
			if move.Shared {
				if !newShow {
					continue
				}
				if _, err := disk.stat(dst, move.To); err == nil {
					continue
				} else if !errors.Is(err, fs.ErrNotExist) {
					return nil, err
				}
			}
			transfers = append(transfers, Transfer{Source: File{Kind: FileNFO, Shared: move.Shared}, To: move.To, Content: move.content})
			continue
		}
		old, err := src.ReadFile(transfers[i].Source.Path)
		if err != nil {
			return nil, err
		}
		if !bytes.Equal(old, move.content) {
			transfers[i].Content = move.content
		}
	}
	slices.SortStableFunc(transfers, func(a, b Transfer) int {
		return boolToInt(a.Source.Kind == FileMedia) - boolToInt(b.Source.Kind == FileMedia)
	})
	return transfers, nil
}

// A scan groups even unrecognised suffixes with the video.
func (f *filer) vacant(base string, ours map[string]bool) error {
	entries, err := f.readDir(path.Dir(base))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(foldKey(entry.Name()), foldKey(path.Base(base))+".") {
			name := path.Join(path.Dir(base), entry.Name())
			if !ours[name] {
				return fmt.Errorf("%s: %w", name, ErrCollision)
			}
		}
	}
	return nil
}

func input(src *os.Root, t Transfer) (io.ReadCloser, error) {
	if t.Content != nil {
		return io.NopCloser(bytes.NewReader(t.Content)), nil
	}
	return src.Open(t.Source.Path)
}

func copyForMove(src, dst *os.Root, t Transfer, name string) error {
	in, err := input(src, t)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	// Never mistake a partial copy for one ready to publish.
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Sync(), out.Close()); err != nil {
		return err
	}
	if t.Content == nil {
		if err = dst.Chtimes(name, t.Source.ModifiedAt, t.Source.ModifiedAt); err != nil {
			return err
		}
	}
	return nil
}

func (disk MoveFS) compareCopy(src, dst *os.Root, t Transfer, name string) error {
	info, err := disk.stat(dst, name)
	if err != nil {
		return err
	}
	size := t.Source.Size
	if t.Content != nil {
		size = int64(len(t.Content))
	}
	if !info.Mode().IsRegular() || info.Size() != size {
		return errors.New("the copy changed size")
	}
	in, err := input(src, t)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := dst.Open(name)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	a, b := make([]byte, 128<<10), make([]byte, 128<<10)
	for left := size; left > 0; {
		n := min(int64(len(a)), left)
		if _, err = io.ReadFull(in, a[:n]); err != nil {
			return err
		}
		if _, err = io.ReadFull(out, b[:n]); err != nil {
			return err
		}
		if !bytes.Equal(a[:n], b[:n]) {
			return errors.New("the copy differs from the original")
		}
		left -= n
	}
	return nil
}

// A rename may have completed just before the process died. Only one end
// may match. In particular an occupied destination is never proof by itself.
func fits(info fs.FileInfo, m Move) bool {
	return info != nil && info.Mode().IsRegular() && info.Size() == m.Size && info.ModTime().Sub(m.PlacedAt).Abs() <= sameTime
}

var ErrUnclearMove = errors.New("cannot tell which file to move")

type relocation struct {
	*filer
	disk       MoveFS
	entry      journalEntry
	checkpoint func(string)
}

func (r *relocation) claim() []byte { return []byte("dlish " + r.entry.Staging) }

func (r *relocation) claimed(name string, info fs.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Size() != int64(len(r.claim())) {
		return false
	}
	b, err := r.root.ReadFile(name)
	return err == nil && bytes.Equal(b, r.claim())
}

func (r *relocation) syncDirs(name string) {
	for name != "." {
		name = path.Dir(name)
		if r.disk.SyncDir != nil {
			_ = r.disk.SyncDir(r.root, name)
		} else {
			_ = r.flush(name)
		}
	}
}

func (r *relocation) rename(from, to string, claimed bool) error {
	if !claimed {
		a, err := r.root.Open(path.Dir(from))
		if err != nil {
			return err
		}
		defer func() { _ = a.Close() }()
		b, err := r.root.Open(path.Dir(to))
		if err != nil {
			return err
		}
		defer func() { _ = b.Close() }()
		rename := r.disk.Rename
		if rename == nil {
			rename = exclusiveRename
		}
		err = rename(int(a.Fd()), path.Base(from), int(b.Fd()), path.Base(to))
		if !errors.Is(err, syscall.ENOSYS) && !errors.Is(err, syscall.EOPNOTSUPP) && !errors.Is(err, syscall.EINVAL) {
			return err
		}
		if err = writeNew(r.root, to, r.claim()); err != nil {
			return err
		}
		r.checkpoint("move claimed")
	}
	info, err := r.disk.stat(r.root, to)
	if err != nil {
		return err
	}
	if !r.claimed(to, info) {
		return ErrCollision
	}
	return r.root.Rename(from, to)
}

func (r *relocation) endpoints() (Move, string, string) {
	e := &r.entry
	if e.Undo {
		m := e.Moves[e.Step-1]
		return m, m.To, m.From
	}
	m := e.Moves[e.Step]
	return m, m.From, m.To
}

// Settle a pending step before attempting any other work, including rollback.
func (r *relocation) settle(ctx context.Context, proceed bool) error {
	e := &r.entry
	m, from, to := r.endpoints()
	a, err := r.disk.stat(r.root, from)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	b, err := r.disk.stat(r.root, to)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	claim := r.claimed(to, b)
	if fits(a, m) == (fits(b, m) && !claim) {
		return fmt.Errorf("%w. Check both %s and %s", ErrUnclearMove, from, to)
	}
	if a != nil && !fits(a, m) {
		return fmt.Errorf("%s changed during the move", from)
	}
	if a != nil && !proceed {
		if claim {
			if err = r.root.Remove(to); err != nil {
				return err
			}
		}
		e.Pending = false
		return r.save(ctx, *e)
	}
	if a != nil {
		if b != nil && !claim {
			return ErrCollision
		}
		if err = r.rename(from, to, claim); err != nil {
			return err
		}
		r.checkpoint("move renamed")
	}
	r.syncDirs(to)
	r.syncDirs(from)
	if e.Undo {
		e.Step--
	} else {
		e.Step++
	}
	e.Pending = false
	return r.save(ctx, *e)
}

func (r *relocation) advance(ctx context.Context) error {
	m, from, to := r.endpoints()
	info, err := r.disk.stat(r.root, from)
	if err != nil {
		return err
	}
	if !fits(info, m) {
		return fmt.Errorf("%s has changed", from)
	}
	if _, err = r.disk.stat(r.root, to); err == nil {
		return ErrCollision
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err = r.flush(from); err != nil {
		return err
	}
	r.syncDirs(from)
	r.entry.Pending = true
	if err = r.save(ctx, r.entry); err != nil {
		return err
	}
	r.checkpoint("move journal")
	return r.settle(ctx, true)
}

func operations(local bool, transfers []Transfer, staging string) []Move {
	var moves []Move
	for i, t := range transfers {
		m := Move{From: t.Source.Path, To: t.To, Kind: t.Source.Kind, Shared: t.Source.Shared, Size: t.Source.Size, PlacedAt: t.Source.ModifiedAt}
		if local && m.From != "" && strings.EqualFold(m.From, m.To) {
			// Two distinct hops also work when a lookup accepts either spelling.
			temp := m
			temp.To = path.Join(staging, fmt.Sprintf("old-%d", i))
			temp.Temporary = true
			moves = append(moves, temp)
			m.From = temp.To
		}
		if !local || t.Content != nil {
			m.From = path.Join(staging, fmt.Sprint(i))
			m.Copy = true
			m.PlacedAt = time.Time{}
		}
		moves = append(moves, m)
	}
	return moves
}

func (r *relocation) prepareCopy(ctx context.Context, src *os.Root, t Transfer, m *Move) error {
	if t.Source.Path != "" && t.Content == nil {
		if err := r.disk.unchanged(src, t.Source); err != nil {
			return err
		}
	}
	if _, err := r.disk.stat(r.root, m.From); errors.Is(err, fs.ErrNotExist) {
		if err = copyForMove(src, r.root, t, m.From); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := r.disk.compareCopy(src, r.root, t, m.From); err != nil {
		return err
	}
	info, err := r.disk.stat(r.root, m.From)
	if err != nil {
		return err
	}
	m.Size, m.PlacedAt = info.Size(), info.ModTime()
	if err = r.save(ctx, r.entry); err != nil {
		return err
	}
	r.checkpoint("move copied")
	return nil
}

func (disk MoveFS) Refile(ctx context.Context, from, to model.Library, transfers []Transfer, j Journal, checkpoint func(string)) ([]File, error) {
	src, err := openLibrary(from)
	if err != nil {
		return nil, err
	}
	defer func() { _ = src.Close() }()
	dst, err := openLibrary(to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dst.Close() }()
	r := relocation{filer: newFiler(dst, j), disk: disk, checkpoint: checkpoint}
	e := &r.entry
	var resume bool
	*e, resume, err = r.load(ctx, to)
	if err != nil {
		return nil, err
	}
	if !resume {
		e.LibraryID = to.ID
		e.Staging = path.Join(stagingRoot, "move-"+rand.Text())
		e.Moves = operations(from.ID == to.ID, transfers, e.Staging)
		for _, t := range transfers {
			if t.Source.Path != "" {
				if err = disk.unchanged(src, t.Source); err != nil {
					return nil, err
				}
			}
		}
		if err = r.save(ctx, *e); err != nil {
			return nil, err
		}
	}
	if len(transfers) == 0 {
		return nil, ErrNoMedia
	}
	expected := operations(from.ID == to.ID, transfers, e.Staging)
	if len(expected) != len(e.Moves) || e.Step < 0 || e.Step > len(expected) || e.Pending && e.Step == len(expected) && !e.Undo {
		return nil, fmt.Errorf("%w. The recorded list of files changed", ErrUnclearMove)
	}
	for i, m := range expected {
		saved := e.Moves[i]
		if saved.From != m.From || saved.To != m.To || saved.Copy != m.Copy || saved.Temporary != m.Temporary {
			return nil, fmt.Errorf("%w. The move journal and plan disagree", ErrUnclearMove)
		}
	}
	if e.Undo {
		return nil, errors.New("the interrupted move was cancelled")
	}
	if e.Pending {
		if err = r.settle(ctx, true); err != nil {
			return nil, err
		}
	}
	if err = dst.MkdirAll(e.Staging, folderMode); err != nil {
		return nil, err
	}
	video := transfers[len(transfers)-1].To
	base := strings.TrimSuffix(video, path.Ext(video))
	ours := map[string]bool{}
	for _, m := range e.Moves[:e.Step] {
		ours[m.To] = true
	}
	if from.ID == to.ID {
		for _, t := range transfers {
			if strings.EqualFold(t.Source.Path, t.To) {
				ours[t.Source.Path] = true
			}
		}
	}
	n := 0
	for i := range e.Moves {
		m := &e.Moves[i]
		t := transfers[n]
		if !m.Temporary {
			n++
		}
		if i < e.Step {
			continue
		}
		if err = checkMarker(src); err != nil {
			return nil, err
		}
		if err = checkMarker(dst); err != nil {
			return nil, err
		}
		if err = r.vacant(base, ours); err != nil {
			return nil, err
		}
		if m.Shared && !m.Temporary {
			if err = r.vacant(strings.TrimSuffix(m.To, path.Ext(m.To)), ours); err != nil {
				return nil, err
			}
		}
		if !m.Temporary {
			if err = r.folders(path.Dir(m.To)); err != nil {
				return nil, err
			}
		}
		if m.Copy {
			if err = r.prepareCopy(ctx, src, t, m); err != nil {
				return nil, err
			}
		}
		if err = r.advance(ctx); err != nil {
			return nil, err
		}
		ours[m.To] = true
	}
	return r.files()
}

func (r *relocation) files() ([]File, error) {
	var files []File
	for _, m := range r.entry.Moves {
		if m.Temporary {
			continue
		}
		info, err := r.disk.stat(r.root, m.To)
		if err != nil {
			return nil, err
		}
		if !fits(info, m) {
			return nil, fmt.Errorf("%s changed during the move", m.To)
		}
		files = append(files, File{Path: m.To, Kind: m.Kind, Shared: m.Shared, Size: m.Size, ModifiedAt: info.ModTime()})
	}
	return files, nil
}

// FinishRefile reverses uncommitted renames in reverse order. A rollback
// uses the same durable cursor as publication and can itself be interrupted.
func (disk MoveFS) FinishRefile(ctx context.Context, to model.Library, j Journal, recorded bool) error {
	root, err := openLibrary(to)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	r := relocation{filer: newFiler(root, j), disk: disk, checkpoint: func(string) {}}
	e := &r.entry
	var ok bool
	*e, ok, err = r.load(ctx, to)
	if err != nil {
		return err
	}
	if !ok {
		if recorded {
			return errors.New("the journal is missing")
		}
		return nil
	}
	if recorded {
		if _, err = r.files(); err != nil {
			return err
		}
	} else {
		if e.Pending {
			if err = r.settle(ctx, e.Undo); err != nil {
				return err
			}
		}
		e.Undo = true
		if err = r.save(ctx, *e); err != nil {
			return err
		}
		for e.Step > 0 {
			if err = r.advance(ctx); err != nil {
				return err
			}
		}
	}
	for i, m := range e.Moves {
		name := m.From
		if recorded {
			if !m.Temporary || !e.Moves[i+1].Copy {
				continue
			}
			name = m.To
		} else if !m.Copy {
			continue
		}
		info, err := disk.stat(root, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fits(info, m) {
			return fmt.Errorf("check the unfinished copy at %s", name)
		}
		if err = root.Remove(name); err != nil {
			return err
		}
	}
	if err = root.Remove(e.Staging); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

func (disk MoveFS) VerifyTransfer(ctx context.Context, from, to model.Library, transfers []Transfer, j Journal) error {
	dst, err := openLibrary(to)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	r := relocation{filer: newFiler(dst, j), disk: disk}
	var ok bool
	r.entry, ok, err = r.load(ctx, to)
	if err != nil {
		return err
	}
	if !ok || r.entry.Step != len(r.entry.Moves) || r.entry.Undo {
		return errors.New("the move has not finished")
	}
	if _, err = r.files(); err != nil {
		return err
	}
	return disk.CheckOriginals(from, to, transfers)
}

// Before unpublishing a copy, make sure its original still exists. A disk
// can come back with just the destination after a crash.
func (disk MoveFS) CheckOriginals(from, to model.Library, transfers []Transfer) error {
	src, err := openLibrary(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	for _, t := range transfers {
		if t.RemoveAfterCopy(from.ID == to.ID) {
			if err = disk.unchanged(src, t.Source); err != nil {
				return err
			}
		}
	}
	return nil
}

// A local rename already consumed the old name. Looking it up again
// could find the destination itself on a case-insensitive share.
func (t Transfer) RemoveAfterCopy(local bool) bool {
	return t.Source.Path != "" && (!local || t.Content != nil && !strings.EqualFold(t.Source.Path, t.To))
}

// A successful exclusive publish while the source still existed separated
// these names. Check again for roots that have since become aliases.
func (disk MoveFS) RemoveOriginal(from, to model.Library, t Transfer) error {
	root, err := openLibrary(from)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err = disk.unchanged(root, t.Source); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	dst, err := openLibrary(to)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	a, err := disk.stat(root, t.Source.Path)
	if err != nil {
		return err
	}
	b, err := disk.stat(dst, t.To)
	if err != nil {
		return err
	}
	if !b.Mode().IsRegular() || t.Content == nil && b.Size() != t.Source.Size {
		return ErrCollision
	}
	if disk.same(a, b) {
		return ErrCollision
	}
	old, err := filepath.EvalSymlinks(filepath.Join(from.Path, t.Source.Path))
	if err != nil {
		return err
	}
	newName, err := filepath.EvalSymlinks(filepath.Join(to.Path, t.To))
	if err != nil {
		return err
	}
	if strings.EqualFold(old, newName) {
		return ErrCollision
	}
	return root.Remove(t.Source.Path)
}

func (disk MoveFS) same(a, b fs.FileInfo) bool {
	if disk.Same != nil {
		return disk.Same(a, b)
	}
	return os.SameFile(a, b)
}

// In addition to positive file identities, check alternate spellings through
// linked and nested libraries. A share may give each spelling its own inode.
func (disk MoveFS) InUse(file Place, others []Place) (bool, error) {
	info, err := disk.lookup(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, other := range others {
		its, err := disk.lookup(other)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if disk.same(info, its) {
			return true, nil
		}
		if !strings.EqualFold(path.Base(file.Path), path.Base(other.Path)) {
			continue
		}
		a, err := filepath.EvalSymlinks(filepath.Join(file.Library.Path, path.Dir(file.Path)))
		if err != nil {
			return false, err
		}
		b, err := filepath.EvalSymlinks(filepath.Join(other.Library.Path, path.Dir(other.Path)))
		if err != nil {
			return false, err
		}
		if strings.EqualFold(a, b) {
			return true, nil
		}
	}
	return false, nil
}

func (disk MoveFS) lookup(p Place) (fs.FileInfo, error) {
	root, err := openLibrary(p.Library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return disk.stat(root, p.Path)
}
