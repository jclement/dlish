// Deleting a filed video. Everything here errs on the side of leaving a file.
package filing

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"time"

	"github.com/jclement/dlish/internal/model"
)

// showNFOName is what Jellyfin reads about a show, in its folder.
const showNFOName = "tvshow.nfo"

// Fate is what Remove does with a file.
type Fate int

// The fates.
const (
	FateGoes   Fate = iota // Remove deletes it
	FateStays              // dlish did not write it, or it has changed since
	FateGone               // it is not there
	FateUnseen             // it cannot be looked at, as in a folder without permission to read
)

// sameTime is how far apart two times of one unchanged file can be. FAT and some network shares keep only
// every second one.
const sameTime = 2 * time.Second

// Examine says what Remove would do now with each of the files, and changes nothing. One that cannot be looked at
// does not keep it from the others: unseen says why for all such files. err is about the library as a whole.
func Examine(library model.Library, files []File) (fates []Fate, unseen, err error) {
	root, err := openLibrary(library)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = root.Close() }()
	fates = make([]Fate, len(files))
	for i, file := range files {
		if fates[i], err = fateOf(root, file); err != nil {
			unseen = errors.Join(unseen, err)
		}
	}
	return fates, unseen, nil
}

func fateOf(root *os.Root, file File) (Fate, error) {
	info, err := root.Lstat(file.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return FateGone, nil
	}
	if err != nil {
		return FateUnseen, fmt.Errorf("looking at %s: %w", file.Path, err)
	}
	isChanged := info.Size() != file.Size || !file.ModifiedAt.IsZero() && info.ModTime().Sub(file.ModifiedAt).Abs() > sameTime
	if file.Found || file.Shared || !info.Mode().IsRegular() || isChanged {
		return FateStays, nil
	}
	return FateGoes, nil
}

// Remove deletes the files of one video from a library, and the folders that this leaves empty. files
// must come from Apply. A file that dlish did not write, or that has changed since, stays, and so does
// everything else in the folder: those left are returned. Where nobody noted when a file was last changed,
// only its size tells. One that is gone already is no error.
//
// It returns ErrNotMounted, and touches nothing, if the library is not there. After any other error it
// can be called again.
func Remove(library model.Library, files []File) (left []File, err error) {
	root, err := openLibrary(library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	folders := map[string]bool{}
	for _, file := range files {
		fate, err := fateOf(root, file)
		if err != nil {
			return left, err
		}
		if fate == FateStays {
			left = append(left, file)
			continue
		}
		if fate == FateGoes {
			if err := root.Remove(file.Path); err != nil {
				return left, fmt.Errorf("deleting %s: %w", file.Path, err)
			}
		}
		folders[path.Dir(file.Path)] = true
	}
	for folder := range folders {
		removeEmpty(root, folder)
	}
	return left, nil
}

// Place is where a file is: its library, and its path in it.
type Place struct {
	Library model.Library
	Path    string
}

// SameFile is os.SameFile, replaced in tests for shares that assign each name a different file number.
type SameFile func(fs.FileInfo, fs.FileInfo) bool

// IsAny requires proof before taking ownership of a file under another name.
func (same SameFile) IsAny(file Place, others []Place) (bool, error) {
	return comparePlaces(file, others, same)
}

// MayBeAny protects a file that could still be in use. On some shares even two spellings
// of one name have different file numbers. An error means the decision has to wait.
func (same SameFile) MayBeAny(file Place, others []Place) (bool, error) {
	return comparePlaces(file, others, func(a, b fs.FileInfo) bool {
		return same(a, b) || a.Size() == b.Size() && a.ModTime().Sub(b.ModTime()).Abs() <= sameTime
	})
}

func comparePlaces(file Place, others []Place, matches SameFile) (bool, error) {
	info, err := lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, other := range others {
		its, err := lstat(other)
		if err == nil && matches(info, its) {
			return true, nil
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	return false, nil
}

// lstat returns fs.ErrNotExist only if the library is there and the file is not.
func lstat(file Place) (fs.FileInfo, error) {
	root, err := openLibrary(file.Library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat(file.Path)
	if err != nil {
		return nil, fmt.Errorf("looking at %s in library %q: %w", file.Path, file.Library.Name, err)
	}
	return info, nil
}

// IsThere reports whether something is at a place.
func IsThere(file Place) (bool, error) {
	_, err := lstat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// removeEmpty deletes a folder if nothing is in it. The disk itself refuses to delete one that holds
// anything, so there is no gap between looking and deleting.
func removeEmpty(root *os.Root, folder string) {
	if folder == "." || folder == stagingRoot {
		return
	}
	if info, err := root.Lstat(folder); err == nil && info.IsDir() {
		_ = root.Remove(folder)
	}
}

// RemoveShow deletes the files of a show itself, as Remove does, and then its folder if nothing is left in it.
// Call it once the show has no video any more.
func RemoveShow(library model.Library, showFolder string, files []File) (left []File, err error) {
	if left, err = Remove(library, files); err != nil {
		return left, err
	}
	root, err := openLibrary(library)
	if err != nil {
		return left, err
	}
	defer func() { _ = root.Close() }()
	removeEmpty(root, showFolder)
	return left, nil
}

// ShowFiles returns which files of a show itself are in its folder, whoever wrote them, by their place in the library.
// It passes over those that cannot be looked at.
func ShowFiles(library model.Library, showFolder string) (found []string, err error) {
	root, err := openLibrary(library)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	names := []string{showNFOName}
	for _, picture := range []string{"poster", "fanart"} {
		for _, extension := range imageExtensions {
			names = append(names, picture+"."+extension)
		}
	}
	for _, name := range names {
		if _, err := root.Lstat(path.Join(showFolder, name)); err == nil {
			found = append(found, path.Join(showFolder, name))
		}
	}
	return found, nil
}

// HasArtwork reports whether a show's folder has a picture of a name, "poster" or "fanart", of any type.
func HasArtwork(library model.Library, showFolder, name string) (bool, error) {
	root, err := openLibrary(library)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	for _, extension := range imageExtensions {
		if _, err := root.Lstat(path.Join(showFolder, name+"."+extension)); err == nil {
			return true, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return false, fmt.Errorf("looking for artwork: %w", err)
		}
	}
	return false, nil
}
