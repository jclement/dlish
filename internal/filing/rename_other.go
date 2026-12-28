//go:build !linux && !darwin

package filing

import "syscall"

func exclusiveRename(int, string, int, string) error { return syscall.ENOSYS }

func shareClock(int) bool { return false }
