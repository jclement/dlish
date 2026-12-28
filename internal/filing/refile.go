// Every rename has two names in the journal before either can change.
package filing

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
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
	Backup  string
	Content []byte
}

// MoveFS has the ordinary disk behaviour at its zero value. Tests can model
// shares with unreliable file numbers, case folding or limited rename support.
type MoveFS struct {
	Space       func(string) (int64, int64, error)
	Open        func(*os.Root, string) (*os.File, error)
	BeforeMedia func() error
	Left        func(string)
	Recovering  bool
	Remove      func(*os.Root, string) error
	SyncFile    func(*os.File) error
	Link        func(*os.Root, string, string) error
	Copy        func(io.Writer, io.Reader) (int64, error)
	Times       func(*os.Root, string, time.Time, time.Time) error
	Identity    SameFile
	ShareClock  func(int) bool
	Stat        func(*os.Root, string) (fs.FileInfo, error)
	Rename      func(int, string, int, string) error
	SyncDir     func(*os.Root, string) error
}

func (disk MoveFS) remove(root *os.Root, name string) error {
	if disk.Remove != nil {
		return disk.Remove(root, name)
	}
	return root.Remove(name)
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
	changed := info.ModTime().UnixMilli() != file.ModifiedAt.UnixMilli()
	if changed {
		corrected, err := disk.ClockCorrection(root, file.Path, info.ModTime().Sub(file.ModifiedAt))
		if err != nil {
			return err
		}
		changed = !corrected
	}
	if !info.Mode().IsRegular() || info.Size() != file.Size || changed {
		return fmt.Errorf("%s has changed", file.Path)
	}
	return nil
}

// ClockCorrection allows for a share adjusting its clock shortly after a write.
func (disk MoveFS) ClockCorrection(root *os.Root, name string, delta time.Duration) (bool, error) {
	if delta.Abs() > sameTime {
		return false, nil
	}
	dir, err := root.Open(path.Dir(name))
	if err != nil {
		return false, err
	}
	defer func() { _ = dir.Close() }()
	clock := disk.ShareClock
	if clock == nil {
		clock = shareClock
	}
	return clock(int(dir.Fd())), nil
}

func DiskSpace(path string) (free, total int64, err error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return 0, 0, fmt.Errorf("measuring the disk of %s: %w", path, err)
	}
	// The types of these fields differ between systems.
	size := int64(stat.Bsize)
	return int64(stat.Bavail) * size, int64(stat.Blocks) * size, nil
}

func (disk MoveFS) room(root *os.Root, need int64) error {
	if need == 0 {
		return nil
	}
	measure := disk.Space
	if measure == nil {
		measure = DiskSpace
	}
	free, _, err := measure(root.Name())
	if err != nil {
		return err
	}
	if free < need {
		return fmt.Errorf("not enough free space for the copy: %w", syscall.ENOSPC)
	}
	return nil
}

func (disk MoveFS) single(root *os.Root, name string) error {
	info, err := disk.stat(root, name)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 || !info.Mode().IsRegular() {
		return fmt.Errorf("cannot move %s between libraries without a single link", name)
	}
	return nil
}

func (t Transfer) bytes() int64 {
	if t.Content != nil {
		return int64(len(t.Content))
	}
	return t.Source.Size
}

// Earlier versions and artwork with no destination stay outside media scans.
func SavedPath(f File) string {
	return fmt.Sprintf("%s/saved-%x%s", stagingRoot, sha256.Sum256([]byte(fmt.Sprint(f.Path, "/", f.ModifiedAt.UnixNano()))), path.Ext(f.Path))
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
		if from.ID != req.Library.ID {
			if err = disk.single(src, file.Path); err != nil {
				return nil, err
			}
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
	if !req.CompleteFolder && from.ID == req.Library.ID && video == plan.MediaPath() {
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
		// A local move renames existing metadata without reading it. A
		// different generated length or a layout change calls for a new NFO.
		t := &transfers[i]
		if t.Source.Size != int64(len(move.content)) || from.Layout != req.Library.Layout {
			t.Content = move.content
			t.Backup = SavedPath(t.Source)
			if _, e := disk.stat(src, t.Backup); !errors.Is(e, fs.ErrNotExist) {
				return nil, ErrCollision
			}
		}
	}
	var need int64
	for _, t := range transfers {
		if from.ID != req.Library.ID || t.Content != nil {
			need += t.bytes()
		}
	}
	if err = disk.room(dst, need); err != nil {
		return nil, err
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

func (disk MoveFS) open(root *os.Root, name string) (*os.File, error) {
	if disk.Open != nil {
		return disk.Open(root, name)
	}
	return root.Open(name)
}

func (disk MoveFS) input(src *os.Root, t Transfer) (io.ReadCloser, error) {
	if t.Content != nil {
		return io.NopCloser(bytes.NewReader(t.Content)), nil
	}
	return disk.open(src, t.Source.Path)
}

func (disk MoveFS) syncFile(file *os.File) error {
	if disk.SyncFile != nil {
		return disk.SyncFile(file)
	}
	return file.Sync()
}

func (disk MoveFS) copyForMove(src, dst *os.Root, t Transfer, m *Move) error {
	name := m.From
	if err := disk.room(dst, t.bytes()); err != nil {
		return err
	}
	in, err := disk.input(src, t)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	// Never mistake a partial copy for one ready to publish.
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, fileMode)
	if err != nil {
		return err
	}
	copyBytes := disk.Copy
	if copyBytes == nil {
		copyBytes = io.Copy
	}
	h := sha256.New()
	_, err = copyBytes(out, io.TeeReader(in, h))
	m.Digest = fmt.Sprintf("%x", h.Sum(nil))
	if err = errors.Join(err, disk.syncFile(out), out.Close()); err != nil {
		return err
	}
	if t.Content == nil {
		setTimes := disk.Times
		if setTimes == nil {
			setTimes = (*os.Root).Chtimes
		}
		if err = setTimes(dst, name, t.Source.ModifiedAt, t.Source.ModifiedAt); err != nil {
			return err
		}
	}
	return nil
}

func (disk MoveFS) compareCopy(src, dst *os.Root, t Transfer, name string, m Move) error {
	info, err := disk.stat(dst, name)
	if err != nil {
		return err
	}
	size := t.bytes()
	if !info.Mode().IsRegular() || info.Size() != size {
		return errors.New("the copy changed size")
	}
	in, err := disk.input(src, t)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := disk.open(dst, name)
	if err != nil {
		return err
	}
	defer func() { _ = out.Close() }()
	h := sha256.New()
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
		h.Write(a[:n])
		left -= n
	}
	for _, reader := range []io.Reader{in, out} {
		if _, err = io.ReadFull(reader, a[:1]); err != io.EOF {
			if err != nil {
				return err
			}
			return errors.New("a file grew during comparison")
		}
	}
	if m.Digest != "" && fmt.Sprintf("%x", h.Sum(nil)) != m.Digest {
		return ErrUnclearMove
	}
	return nil
}

// A rename may have completed just before the process died. Only one end
// may match. In particular an occupied destination is never proof by itself.
func fits(info fs.FileInfo, m Move) bool {
	return info != nil && info.Mode().IsRegular() && info.Size() == m.Size && info.ModTime().Sub(m.PlacedAt).Abs() <= sameTime
}

// Some shares restore the write time on rename. Only a copy made by
// this move has a digest that can vouch for it under a different time.
func (disk MoveFS) copyTime(root *os.Root, name string, info fs.FileInfo, m *Move) error {
	if !m.Copy || m.Incomplete || m.Found || info == nil || !info.Mode().IsRegular() || info.Size() != m.Size || info.ModTime().Equal(m.PlacedAt) {
		return nil
	}
	if err := disk.verifyDigest(root, name, *m); err != nil {
		return err
	}
	m.PlacedAt, m.Changed = info.ModTime(), changedAt(info)
	return nil
}

var ErrUnclearMove = errors.New("cannot tell which file to move")

type relocation struct {
	*filer
	disk       MoveFS
	entry      journalEntry
	checkpoint func(string)
}

func unsupported(err error) bool {
	// A failed close can accompany an unsupported sync. Do not lose it.
	if group, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range group.Unwrap() {
			if !unsupported(e) {
				return false
			}
		}
		return true
	}
	if cause := errors.Unwrap(err); cause != nil {
		return unsupported(cause)
	}
	return errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EINVAL)
}

func (r *relocation) syncDirs(name string) error {
	for name != "." {
		name = path.Dir(name)
		var err error
		if r.disk.SyncDir != nil {
			err = r.disk.SyncDir(r.root, name)
		} else {
			err = r.flush(name)
		}
		if err != nil && !unsupported(err) {
			return fmt.Errorf("could not save the folder %s: %w", name, err)
		}
	}
	return nil
}

func (r *relocation) exclusive(from, to string) error {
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
	return rename(int(a.Fd()), path.Base(from), int(b.Fd()), path.Base(to))
}

var ErrNoExclusive = errors.New("this library cannot move files without risking an overwrite")

func (r *relocation) link(from, to string) error {
	link := r.disk.Link
	if link == nil {
		link = (*os.Root).Link
	}
	if err := link(r.root, from, to); unsupported(err) {
		return ErrNoExclusive
	} else {
		return err
	}
}

func (r *relocation) sameNames(a, b string) bool {
	x, err := r.disk.stat(r.root, a)
	if err != nil {
		return false
	}
	y, err := r.disk.stat(r.root, b)
	if err != nil {
		return false
	}
	same := r.disk.Identity
	if same == nil {
		same = os.SameFile
	}
	return same(x, y)
}

func (r *relocation) cleanProbes() error {
	names := []string{r.entry.Staging + "-probe", r.entry.Staging + "-probe-new"}
	for _, m := range r.entry.Moves {
		if m.Retire != "" {
			names = append(names, m.Retire+"-parent")
		}
	}
	for _, name := range names {
		if err := r.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

// Probe with private, disposable names before touching the first public file.
func (r *relocation) supported() (err error) {
	// Use a regular file like the video. A share may treat folders differently.
	a := r.entry.Staging + "-probe"
	b := a + "-new"
	if err = r.cleanProbes(); err != nil {
		return err
	}
	if err = writeNew(r.root, a, nil); err != nil {
		return err
	}
	if err = r.exclusive(a, b); err == nil {
		return r.root.Remove(b)
	}
	defer func() { err = errors.Join(err, r.root.Remove(a)) }()
	if !unsupported(err) {
		return err
	}
	if err = r.link(a, b); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, r.root.Remove(b)) }()
	if !r.sameNames(a, b) {
		return ErrNoExclusive
	}
	return nil
}

func (disk MoveFS) digest(root *os.Root, name string) (string, error) {
	f, err := disk.open(root, name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (disk MoveFS) verifyDigest(root *os.Root, name string, m Move) error {
	if m.Digest == "" {
		return ErrUnclearMove
	}
	got, err := disk.digest(root, name)
	if err != nil {
		return err
	}
	if got != m.Digest {
		return fmt.Errorf("%w. The contents of %s changed", ErrUnclearMove, name)
	}
	return nil
}

// A hard link is a fallback only when the disk can prove both names
// refer to the same file. Never replace an occupied name.
func (r *relocation) rename(ctx context.Context, from, to string) error {
	err := r.exclusive(from, to)
	if !unsupported(err) {
		return err
	}
	i := r.entry.Step
	if r.entry.Undo {
		i--
	}
	r.entry.Moves[i].Linked = true
	if err = r.save(ctx, r.entry); err != nil {
		return err
	}
	if err = r.link(from, to); err != nil {
		return err
	}
	r.checkpoint("move linked")
	return r.finishLink(from, to)
}

func (r *relocation) finishLink(from, to string) error {
	if err := r.syncDirs(to); err != nil {
		return err
	}
	if !r.sameNames(from, to) {
		return ErrUnclearMove
	}
	return r.disk.remove(r.root, from)
}

func (r *relocation) endpoints() (*Move, string, string) {
	e := &r.entry
	if e.Undo {
		m := &e.Moves[e.Step-1]
		return m, m.To, m.From
	}
	m := &e.Moves[e.Step]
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
	if err = r.disk.copyTime(r.root, from, a, m); err != nil {
		return err
	}
	if a == nil {
		if err = r.disk.copyTime(r.root, to, b, m); err != nil {
			return err
		}
	}
	if m.Linked && fits(a, *m) && fits(b, *m) && r.sameNames(from, to) {
		if err = r.finishLink(from, to); err != nil {
			return err
		}
		a = nil
	}
	if fits(a, *m) == fits(b, *m) {
		return fmt.Errorf("%w. Check both %s and %s", ErrUnclearMove, from, to)
	}
	if a != nil && !fits(a, *m) {
		return fmt.Errorf("%w. %s changed", ErrUnclearMove, from)
	}
	if a != nil && !proceed {
		e.Pending = false
		return r.save(ctx, *e)
	}
	if a != nil {
		if b != nil {
			return ErrCollision
		}
		if m.Copy && (r.entry.Undo || r.disk.Recovering || changedAt(a) != m.Changed) {
			if err = r.disk.verifyDigest(r.root, from, *m); err != nil {
				return err
			}
		}
		if err = r.rename(ctx, from, to); err != nil {
			return err
		}
		if m.Copy {
			info, err := r.disk.stat(r.root, to)
			if err != nil {
				return err
			}
			if err = r.disk.copyTime(r.root, to, info, m); err != nil {
				return err
			}
			m.Changed = changedAt(info)
		}
		r.checkpoint("move renamed")
	}
	if err = r.syncDirs(to); err != nil {
		return err
	}
	if err = r.syncDirs(from); err != nil {
		return err
	}
	if m.Copy && a == nil {
		if err = r.disk.verifyDigest(r.root, to, *m); err != nil {
			return err
		}
	}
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
	if m.KeepExisting {
		if r.entry.Undo {
			r.entry.Step--
		} else {
			r.entry.Step++
		}
		return r.save(ctx, r.entry)
	}
	info, err := r.disk.stat(r.root, from)
	if err != nil {
		return err
	}
	if err = r.disk.copyTime(r.root, from, info, m); err != nil {
		return err
	}
	if !fits(info, *m) {
		return fmt.Errorf("%s has changed", from)
	}
	if _, err = r.disk.stat(r.root, to); err == nil {
		return ErrCollision
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// Filing already synced the contents. Even a read-only sync before
	// a later rename can make a share restore the original write time.
	if err = r.syncDirs(from); err != nil {
		return err
	}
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
		m := Move{Index: i, From: t.Source.Path, To: t.To, Kind: t.Source.Kind, Shared: t.Source.Shared, Size: t.Source.Size, PlacedAt: t.Source.ModifiedAt}
		if local && m.From == m.To && t.Content == nil {
			m.KeepExisting = true
			moves = append(moves, m)
			continue
		}
		if t.removeAfterCopy(local) {
			m.Retire = fmt.Sprintf("%s-source-%d", staging, i)
		}
		if local && m.From != "" && (t.Backup != "" || strings.EqualFold(m.From, m.To)) {
			// Two distinct hops also work when a lookup accepts either spelling.
			temp := m
			temp.To = path.Join(staging, fmt.Sprintf("old-%d", i))
			if t.Backup != "" {
				temp.To = t.Backup
			}
			temp.Temporary = true
			moves = append(moves, temp)
			m.From = temp.To
		}
		if !local || t.Content != nil {
			m.From = path.Join(staging, fmt.Sprint(i))
			m.Copy = true
			m.Incomplete = true
			m.PlacedAt = time.Time{}
		}
		moves = append(moves, m)
	}
	return moves
}

// A crash can leave a complete file under the incomplete flag. Only a
// short private write is disposable without a fresh comparison.
func (r *relocation) discardCopy(src *os.Root, t Transfer, m Move, info fs.FileInfo) error {
	if !info.Mode().IsRegular() {
		return ErrCollision
	}
	if !m.Incomplete || info.Size() >= t.bytes() {
		if err := r.disk.checkPair(src, r.root, t, m, m.From); err != nil {
			return err
		}
	} else if t.Content == nil {
		if err := r.disk.single(src, t.Source.Path); err != nil {
			return err
		}
		if err := r.disk.unchanged(src, t.Source); err != nil {
			return err
		}
	}
	return r.disk.remove(r.root, m.From)
}

func (r *relocation) prepareCopy(ctx context.Context, src *os.Root, t Transfer, m *Move) error {
	var before int64
	if t.Content == nil {
		if err := r.disk.single(src, t.Source.Path); err != nil {
			return err
		}
		if err := r.disk.unchanged(src, t.Source); err != nil {
			return err
		}
		info, err := r.disk.stat(src, t.Source.Path)
		if err != nil {
			return err
		}
		before = changedAt(info)
	}
	if m.Incomplete {
		// The intent precedes creation, so a short write or a failed timestamp
		// update can always be discarded in this job's private directory.
		if info, err := r.disk.stat(r.root, m.From); err == nil {
			if err = r.discardCopy(src, t, *m, info); err != nil {
				return err
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := r.disk.copyForMove(src, r.root, t, m); err != nil {
			return err
		}
		r.checkpoint("move written")
	}
	if t.Content == nil {
		info, err := r.disk.stat(src, t.Source.Path)
		if err != nil {
			return err
		}
		if before != changedAt(info) {
			return ErrUnclearMove
		}
	}
	info, err := r.disk.stat(r.root, m.From)
	if err != nil {
		return err
	}
	if info.Size() != t.bytes() {
		return io.ErrShortWrite
	}
	if !m.Incomplete || t.Content == nil || src.Name() != r.root.Name() {
		if err = r.disk.verifyDigest(r.root, m.From, *m); err != nil {
			return err
		}
	}
	m.Size, m.PlacedAt, m.Changed = info.Size(), info.ModTime(), changedAt(info)
	m.Incomplete = false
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
		if from.ID != to.ID {
			for _, t := range transfers {
				if t.Source.Path != "" {
					if err = disk.single(src, t.Source.Path); err != nil {
						return nil, err
					}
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
		if saved.Index != m.Index || saved.Retire != m.Retire || saved.From != m.From || saved.To != m.To || saved.Copy != m.Copy || saved.Temporary != m.Temporary {
			return nil, fmt.Errorf("%w. The move journal and plan disagree", ErrUnclearMove)
		}
	}
	// Older workers began rollback when a share reset a copy's time,
	// then stopped on that same mismatch before the reverse rename.
	if e.Undo && !e.Pending && e.Step > 0 && len(e.Rejected) == 0 && from.ID != to.ID {
		m := &e.Moves[e.Step-1]
		info, err := disk.stat(dst, m.To)
		if err != nil {
			return nil, err
		}
		if !fits(info, *m) {
			if err = disk.copyTime(dst, m.To, info, m); err != nil {
				return nil, err
			}
			if fits(info, *m) {
				e.Undo = false
				if err = r.save(ctx, *e); err != nil {
					return nil, err
				}
			}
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
	if e.Step == 0 {
		if err = r.supported(); err != nil {
			return nil, err
		}
		if from.ID != to.ID {
			// Retirement must be possible on the source disk as well.
			if err = src.MkdirAll(stagingRoot, folderMode); err != nil {
				return nil, err
			}
			source := relocation{filer: newFiler(src, j), disk: disk, entry: *e}
			if err = source.supported(); err != nil {
				return nil, err
			}
		}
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
	for i := range e.Moves {
		m := &e.Moves[i]
		t := transfers[m.Index]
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
		if m.Kind == FileMedia && disk.BeforeMedia != nil {
			if err = disk.BeforeMedia(); err != nil {
				return nil, err
			}
			disk.BeforeMedia = nil
		}
		if err = r.advance(ctx); err != nil {
			return nil, err
		}
		ours[m.To] = true
	}
	return r.files(ctx, false)
}

func changedAt(info fs.FileInfo) int64 {
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return changeTime(s)
	}
	return 0
}

// After the switch, a retry must see the same time in the catalog and
// journal. Standalone filing journals have no catalog to update.
type timeJournal interface {
	SaveTime(ctx context.Context, entry []byte, name string, shared bool, size int64, before, after time.Time) error
}

func (r *relocation) saveTime(ctx context.Context, m Move, before time.Time) error {
	j, ok := r.journal.(timeJournal)
	if !ok {
		return r.save(ctx, r.entry)
	}
	entry, err := json.Marshal(r.entry)
	if err != nil {
		return err
	}
	return j.SaveTime(ctx, entry, m.To, m.Shared, m.Size, before, m.PlacedAt)
}

func (r *relocation) files(ctx context.Context, mediaOnly bool) ([]File, error) {
	var files []File
	updated := false
	for i, m := range r.entry.Moves {
		if m.Temporary || mediaOnly && m.Kind != FileMedia {
			continue
		}
		info, err := r.disk.stat(r.root, m.To)
		if err != nil {
			return nil, err
		}
		if err = r.disk.copyTime(r.root, m.To, info, &m); err != nil {
			return nil, err
		}
		if !fits(info, m) {
			return nil, fmt.Errorf("%s changed during the move", m.To)
		}
		if m.Copy && (r.disk.Recovering || m.Changed != changedAt(info)) {
			if err = r.disk.verifyDigest(r.root, m.To, m); err != nil {
				return nil, err
			}
		}
		if before := r.entry.Moves[i].PlacedAt; !m.PlacedAt.Equal(before) {
			r.entry.Moves[i] = m
			if mediaOnly {
				if err = r.saveTime(ctx, m, before); err != nil {
					return nil, err
				}
			} else {
				updated = true
			}
		}
		files = append(files, File{Path: m.To, Kind: m.Kind, Shared: m.Shared, Size: m.Size, ModifiedAt: info.ModTime()})
	}
	if updated {
		return files, r.save(ctx, r.entry)
	}
	return files, nil
}

// FinishRefile reverses uncommitted renames in reverse order. A rollback
// uses the same durable cursor as publication and can itself be interrupted.
func (disk MoveFS) FinishRefile(ctx context.Context, from, to model.Library, transfers []Transfer, j Journal, recorded bool) error {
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
	if err = r.cleanProbes(); err != nil {
		return err
	}
	if recorded {
		if _, err = r.files(ctx, true); err != nil {
			return err
		}
	} else {
		src, err := openLibrary(from)
		if err != nil {
			return err
		}
		defer func() { _ = src.Close() }()
		if from.ID != to.ID {
			source := relocation{filer: newFiler(src, j), entry: *e}
			if err = source.cleanProbes(); err != nil {
				return err
			}
		}
		if e.Pending {
			if e.Undo {
				m, from, to := r.endpoints()
				if m.Copy {
					if _, statErr := disk.stat(root, from); errors.Is(statErr, fs.ErrNotExist) {
						from = to
					}
					if err = disk.checkPair(src, root, transfers[m.Index], *m, from); err != nil {
						return err
					}
				}
			}
			if err = r.settle(ctx, e.Undo); err != nil {
				return err
			}
		}
		// Check the entire set before undo takes a public name away. The source
		// root may now lead to the destination through a second mount.
		for _, m := range e.Moves[:e.Step] {
			if m.Copy {
				if err = disk.checkPair(src, root, transfers[m.Index], m, m.To); err != nil {
					return err
				}
			}
		}
		e.Undo = true
		if err = r.save(ctx, *e); err != nil {
			return err
		}
		for e.Step > 0 {
			m := e.Moves[e.Step-1]
			if m.Copy {
				if err = disk.checkPair(src, root, transfers[m.Index], m, m.To); err != nil {
					return err
				}
			}
			if err = r.advance(ctx); err != nil {
				if m.Kind != FileMedia && errors.Is(err, ErrCollision) && !e.Pending {
					e.Rejected = append(e.Rejected, m.To)
					e.Step--
					if err = r.save(ctx, *e); err != nil {
						return err
					}
					continue
				}
				return err
			}
		}
		for _, m := range e.Moves {
			if !m.Copy || slices.Contains(e.Rejected, m.To) {
				continue
			}
			info, err := disk.stat(root, m.From)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err = r.discardCopy(src, transfers[m.Index], m, info); err != nil {
				return err
			}
			if err = r.syncDirs(m.From); err != nil {
				return err
			}
		}
	}
	for _, name := range e.Rejected {
		if disk.Left != nil {
			disk.Left(name)
		}
	}
	if err = disk.remove(root, e.Staging); errors.Is(err, fs.ErrNotExist) || len(e.Rejected) > 0 && errors.Is(err, syscall.ENOTEMPTY) {
		return nil
	}
	return err
}

func (disk MoveFS) VerifyTransfer(ctx context.Context, from, to model.Library, transfers []Transfer, j Journal) ([]File, error) {
	dst, err := openLibrary(to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dst.Close() }()
	r := relocation{filer: newFiler(dst, j), disk: disk}
	var ok bool
	r.entry, ok, err = r.load(ctx, to)
	if err != nil {
		return nil, err
	}
	if !ok || r.entry.Step != len(r.entry.Moves) || r.entry.Undo {
		return nil, errors.New("the move has not finished")
	}
	files, err := r.files(ctx, false)
	if err != nil {
		return nil, err
	}
	return files, disk.checkOriginals(from, to, transfers)
}

// Before unpublishing a copy, make sure its original still exists. A disk
// can come back with just the destination after a crash.
func (disk MoveFS) checkOriginals(from, to model.Library, transfers []Transfer) error {
	src, err := openLibrary(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	for _, t := range transfers {
		if t.removeAfterCopy(from.ID == to.ID) {
			if err = disk.unchanged(src, t.Source); err != nil {
				return err
			}
		}
	}
	return nil
}

// A local rename already consumed the old name. Looking it up again
// could find the destination itself on a case-insensitive share.
func (t Transfer) removeAfterCopy(local bool) bool {
	return t.Source.Path != "" && !local && t.Content == nil
}

// The server may give one name several file numbers. Require a single
// link and, for matching names, prove the parents differ with a private
// directory visible through exactly one handle, even across mount points.
func (disk MoveFS) distinct(src, dst *os.Root, a, b, private string) error {
	x, err := disk.stat(src, a)
	if err != nil {
		return err
	}
	y, err := disk.stat(dst, b)
	if err != nil {
		return err
	}
	same := disk.Identity
	if same == nil {
		same = os.SameFile
	}
	if same(x, y) {
		return ErrUnclearMove
	}
	for _, info := range []fs.FileInfo{x, y} {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || !info.Mode().IsRegular() {
			return ErrUnclearMove
		}
	}
	if foldKey(a) != foldKey(b) {
		return nil
	}
	if private == "" {
		return ErrUnclearMove
	}
	probe := private + "-parent"
	if err = src.MkdirAll(stagingRoot, folderMode); err != nil {
		return err
	}
	if err = src.Remove(probe); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err = src.Mkdir(probe, folderMode); err != nil {
		return err
	}
	_, seen := disk.stat(dst, probe)
	if err = src.Remove(probe); err != nil {
		return err
	}
	if !errors.Is(seen, fs.ErrNotExist) {
		return ErrUnclearMove
	}
	return nil
}

func (disk MoveFS) checkPair(src, dst *os.Root, t Transfer, m Move, name string) error {
	if err := checkMarker(src); err != nil {
		return err
	}
	if err := checkMarker(dst); err != nil {
		return err
	}
	// Generated bytes have their own complete copy in the durable plan.
	if t.Content == nil {
		if err := disk.unchanged(src, t.Source); err != nil {
			return err
		}
		if err := disk.distinct(src, dst, t.Source.Path, name, m.Retire); err != nil {
			return err
		}
	}
	return disk.compareCopy(src, dst, t, name, m)
}

// Move the original out of the public namespace without replacing anything.
// Compare the private file with the published one immediately before unlink.
func (disk MoveFS) RemoveOriginal(ctx context.Context, from, to model.Library, t Transfer, j Journal, checkpoint func(string)) error {
	src, err := openLibrary(from)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	dst, err := openLibrary(to)
	if err != nil {
		return err
	}
	defer func() { _ = dst.Close() }()
	e, ok, err := newFiler(dst, j).load(ctx, to)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(e.Moves, func(m Move) bool { return m.To == t.To && m.Retire != "" })
	if !ok || i < 0 {
		return ErrUnclearMove
	}
	m := &e.Moves[i]
	if m.Removed {
		return nil
	}
	r := relocation{filer: newFiler(src, j), disk: disk, entry: e, checkpoint: checkpoint}
	info, err := disk.stat(dst, t.To)
	if err != nil {
		return err
	}
	before := m.PlacedAt
	if err = disk.copyTime(dst, t.To, info, m); err != nil {
		return err
	}
	if !fits(info, *m) {
		return ErrUnclearMove
	}
	if changedAt(info) != m.Changed || disk.Recovering {
		if err = disk.verifyDigest(dst, t.To, *m); err != nil {
			return err
		}
	}
	if !before.Equal(m.PlacedAt) {
		if err = r.saveTime(ctx, *m, before); err != nil {
			return err
		}
	}
	_, privateErr := disk.stat(src, m.Retire)
	if privateErr != nil && !errors.Is(privateErr, fs.ErrNotExist) {
		return privateErr
	}
	if !m.Retired {
		_, oldErr := disk.stat(src, t.Source.Path)
		if oldErr != nil && !errors.Is(oldErr, fs.ErrNotExist) {
			return oldErr
		}
		if oldErr == nil {
			if privateErr == nil {
				if !r.sameNames(t.Source.Path, m.Retire) {
					return ErrUnclearMove
				}
				if err = r.finishLink(t.Source.Path, m.Retire); err != nil {
					return err
				}
			} else {
				if err = disk.unchanged(src, t.Source); err != nil {
					return err
				}
				if err = disk.distinct(src, dst, t.Source.Path, t.To, m.Retire); err != nil {
					return err
				}
				if err = src.MkdirAll(stagingRoot, folderMode); err != nil {
					return err
				}
				if err = r.exclusive(t.Source.Path, m.Retire); unsupported(err) {
					if err = r.link(t.Source.Path, m.Retire); err != nil {
						return err
					}
					err = r.finishLink(t.Source.Path, m.Retire)
				}
				if err != nil {
					return err
				}
				privateErr = nil
			}
		}
		if err = r.syncDirs(t.Source.Path); err != nil {
			return err
		}
		if err = r.syncDirs(m.Retire); err != nil {
			return err
		}
		// From here on, the old public name belongs to whoever uses it next.
		m.Retired = true
		if err = r.save(ctx, e); err != nil {
			return err
		}
		checkpoint("move retired")
	}
	if privateErr == nil {
		t.Source.Path = m.Retire
		if err = disk.checkPair(src, dst, t, *m, t.To); err != nil {
			return err
		}
		if err = disk.remove(src, m.Retire); err != nil {
			return err
		}
	}
	if err = r.syncDirs(m.Retire); err != nil {
		return err
	}
	m.Removed = true
	return r.save(ctx, e)
}

// CanSaveEarlier also checks shared artwork with no target in a video library.
func (disk MoveFS) CanSaveEarlier(lib model.Library, f File) bool {
	root, err := openLibrary(lib)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return disk.unchanged(root, f) == nil && disk.single(root, f.Path) == nil
}

// SaveEarlier keeps metadata that has no identical successor out of the
// public library. It never replaces an existing file, even on retry.
func (disk MoveFS) SaveEarlier(lib model.Library, f File, backup string) error {
	root, err := openLibrary(lib)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err = disk.single(root, f.Path); err != nil {
		return err
	}
	if err = disk.unchanged(root, f); err != nil {
		return err
	}
	if err = root.MkdirAll(stagingRoot, folderMode); err != nil {
		return err
	}
	r := relocation{filer: newFiler(root, nil), disk: disk}
	if err = r.exclusive(f.Path, backup); unsupported(err) {
		if err = r.link(f.Path, backup); err != nil {
			return err
		}
		err = r.finishLink(f.Path, backup)
	}
	if err != nil {
		return err
	}
	return errors.Join(r.syncDirs(backup), r.syncDirs(f.Path))
}
