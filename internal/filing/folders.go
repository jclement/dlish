package filing

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"syscall"

	"github.com/jclement/dlish/internal/model"
)

// A folder we found, including one from before we kept track, is never
// ours to clean up after a move. Remember only mkdir calls that succeeded.
type folderJournal interface {
	MadeFolder(name, identity string) error
}

func (f *filer) folders(name string) error {
	j, ok := f.journal.(folderJournal)
	if !ok {
		return f.root.MkdirAll(name, folderMode)
	}
	if name == "." {
		return nil
	}
	if err := f.folders(path.Dir(name)); err != nil {
		return err
	}
	err := f.root.Mkdir(name, folderMode)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if key := folderIdentity(f.root, name); key != "" {
		return j.MadeFolder(name, key)
	}
	return nil
}

func folderIdentity(root *os.Root, name string) string {
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() {
		return ""
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || stat.Ino == 0 {
		return ""
	}
	return fmt.Sprintf("%d/%d", stat.Dev, stat.Ino)
}

// Prune never follows a replacement symlink or removes a nonempty folder.
func Prune(lib model.Library, name, identity string) bool {
	if name == "." || name == stagingRoot || identity == "" {
		return false
	}
	root, err := openLibrary(lib)
	if err != nil {
		return false
	}
	defer func() { _ = root.Close() }()
	return folderIdentity(root, name) == identity && root.Remove(name) == nil
}
