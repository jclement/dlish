package filing

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func exclusiveRename(a int, old string, b int, name string) error {
	return unix.RenameatxNp(a, old, b, name, unix.RENAME_EXCL)
}

func shareClock(fd int) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(fd, &stat) == nil && unix.ByteSliceToString(stat.Fstypename[:]) == "smbfs"
}

func changeTime(s *syscall.Stat_t) int64 { return s.Ctimespec.Nano() }
