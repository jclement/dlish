// Library folders: the marker that proves the right disk is mounted, the check that dlish can
// really write there, and the hidden staging folders where downloads happen.
package filing

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"syscall"

	"github.com/jclement/dlish/internal/model"
)

const (
	// MarkerName is the file at the root of every library. If it is absent, the disk is taken to
	// be unmounted and nothing in the library is changed.
	MarkerName  = ".dlish-library"
	stagingRoot = ".dlish"

	markerText = "This folder is a dlish library. dlish changes nothing here while this file is missing.\n"

	// The process umask decides the final permissions, so a shared group can be given access.
	folderMode = 0o777
	fileMode   = 0o666
)

var (
	// ErrNotMounted means the library's marker or folder is absent.
	ErrNotMounted = errors.New("the library's " + MarkerName + " file is missing, so its disk may not be mounted")
	// ErrNoMedia means staging holds no video or audio file dlish recognises.
	ErrNoMedia = errors.New("the download left no video or audio file that dlish recognises")
	// ErrCollision means a different file already has the name. It is never overwritten.
	ErrCollision = errors.New("a different file already has this name")
)

// CheckStep names the part of a library check that failed.
type CheckStep string

const (
	CheckOpen   CheckStep = "open"
	CheckMarker CheckStep = "marker"
	CheckCreate CheckStep = "create"
	CheckRename CheckStep = "rename"
	CheckDelete CheckStep = "delete"
)

// CheckError says exactly what dlish could not do in a library, and with which path.
type CheckError struct {
	Step CheckStep
	Path string
	Err  error
}

func (e *CheckError) Error() string {
	action := map[CheckStep]string{
		CheckOpen: "open the folder", CheckMarker: "find the " + MarkerName + " marker in",
		CheckCreate: "create a file in", CheckRename: "rename a file in", CheckDelete: "delete a file in",
	}[e.Step]
	return fmt.Sprintf("dlish cannot %s %s: %v", action, e.Path, e.Err)
}

func (e *CheckError) Unwrap() error { return e.Err }

// InitLibrary creates a library's folder and marker. Call it only when someone adds a library:
// doing it at every start would mark the empty mount point of a disk that is not there.
func InitLibrary(libraryPath string) error {
	if err := os.MkdirAll(libraryPath, folderMode); err != nil {
		return fmt.Errorf("creating library folder: %w", err)
	}
	root, err := os.OpenRoot(libraryPath)
	if err != nil {
		return fmt.Errorf("opening library folder: %w", err)
	}
	defer func() { _ = root.Close() }()
	if err := writeNew(root, MarkerName, []byte(markerText)); err != nil && !errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("creating library marker: %w", err)
	}
	return checkMarker(root)
}

// CheckMounted returns ErrNotMounted, or why the folder cannot be read. It writes nothing, so it can
// run often without waking a sleeping disk.
func CheckMounted(libraryPath string) error {
	root, err := openLibrary(model.Library{Path: libraryPath, Name: filepath.Base(libraryPath)})
	if err != nil {
		return err
	}
	return root.Close()
}

// CheckLibrary proves that the marker is present and that creating, renaming and deleting all
// work, using one small temporary file. A failure is a *CheckError.
func CheckLibrary(libraryPath string) error {
	fail := func(step CheckStep, err error) error { return &CheckError{Step: step, Path: libraryPath, Err: err} }
	root, err := os.OpenRoot(libraryPath)
	if err != nil {
		return fail(CheckOpen, err)
	}
	defer func() { _ = root.Close() }()
	if err := checkMarker(root); err != nil {
		return fail(CheckMarker, err)
	}
	// Staging to library is the rename that filing depends on, so test exactly that one.
	name := ".dlish-check-" + rand.Text()
	staged := path.Join(stagingRoot, name)
	if err := root.MkdirAll(stagingRoot, folderMode); err != nil {
		return fail(CheckCreate, err)
	}
	if err := writeNew(root, staged, []byte("dlish write test\n")); err != nil {
		return fail(CheckCreate, err)
	}
	if err := root.Rename(staged, name); err != nil {
		return fail(CheckRename, errors.Join(err, root.Remove(staged)))
	}
	if err := root.Remove(name); err != nil {
		return fail(CheckDelete, err)
	}
	return nil
}

func checkMarker(root *os.Root) error {
	info, err := root.Lstat(MarkerName)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrNotMounted
	}
	if err != nil {
		return fmt.Errorf("reading library marker: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not an ordinary file", MarkerName)
	}
	return nil
}

// openLibrary opens a library that is present and marked.
func openLibrary(library model.Library) (*os.Root, error) {
	root, err := os.OpenRoot(library.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("library %q: %w", library.Name, ErrNotMounted)
	}
	if err != nil {
		return nil, fmt.Errorf("opening library %q: %w", library.Name, err)
	}
	if err := checkMarker(root); err != nil {
		return nil, errors.Join(fmt.Errorf("library %q: %w", library.Name, err), root.Close())
	}
	return root, nil
}

// OpenFiled opens a file in a library for reading. path is relative to the library, with "/". It returns
// ErrNotMounted, or fs.ErrNotExist when the library is there and the file is not. Anything but an
// ordinary file is refused, and a named pipe cannot hold the caller up.
func OpenFiled(library model.Library, path string) (*os.File, error) {
	root, err := openLibrary(library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(filepath.FromSlash(path), os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, fmt.Errorf("opening a file of library %q: %w", library.Name, err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("it is not an ordinary file")
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("opening a file of library %q: %w", library.Name, err), file.Close())
	}
	return file, nil
}

// ---- Staging ----

// stagingDir names a job's folder. The hash of the video matters after a database is lost: job
// numbers start again, and job 7 must not file what an older job 7 left behind.
func stagingDir(job int64, media model.Media) string {
	return path.Join(stagingRoot, fmt.Sprintf("%d-%s", job, shortHash(media.Extractor+"\x00"+media.ID)))
}

// StagingPath returns the same path without creating anything.
func StagingPath(library model.Library, job int64, media model.Media) string {
	return filepath.Join(library.Path, filepath.FromSlash(stagingDir(job, media)))
}

// PrepareStaging creates a job's staging folder and returns its absolute path, for yt-dlp to write
// into. An existing folder is kept as it is, so an interrupted download can resume.
func PrepareStaging(library model.Library, job int64, media model.Media) (string, error) {
	root, err := openLibrary(library)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	dir := stagingDir(job, media)
	if err := root.MkdirAll(dir, folderMode); err != nil {
		return "", fmt.Errorf("creating staging folder: %w", err)
	}
	return filepath.Join(library.Path, filepath.FromSlash(dir)), nil
}

// DiscardStaging deletes a cancelled job's staging folder and nothing else.
func DiscardStaging(library model.Library, job int64, media model.Media) error {
	root, err := openLibrary(library)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.RemoveAll(stagingDir(job, media)); err != nil {
		return fmt.Errorf("deleting staging folder: %w", err)
	}
	return nil
}

// writeNew writes a file that must not exist yet. O_EXCL also refuses a symlink left in its place.
func writeNew(root *os.Root, name string, content []byte) error {
	file, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	return errors.Join(err, file.Close())
}
