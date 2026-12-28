package filing

import (
	"syscall"

	"golang.org/x/sys/unix"
)

func exclusiveRename(a int, old string, b int, name string) error {
	return unix.Renameat2(a, old, b, name, unix.RENAME_NOREPLACE)
}

func shareClock(fd int) bool {
	var stat unix.Statfs_t
	if unix.Fstatfs(fd, &stat) != nil {
		return false
	}
	switch uint32(stat.Type) {
	case unix.CIFS_SUPER_MAGIC, unix.SMB2_SUPER_MAGIC, unix.SMB_SUPER_MAGIC:
		return true
	}
	return false
}

func changeTime(s *syscall.Stat_t) int64 { return s.Ctim.Nano() }
