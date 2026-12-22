package boardfiles

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// renameExclusive renames in one step and fails if the new name exists.
func renameExclusive(fromFD int, from string, toFD int, to string) error {
	return unix.Renameat2(fromFD, from, toFD, to, unix.RENAME_NOREPLACE)
}

func birth(path string, stat *syscall.Stat_t) (string, error) {
	var x unix.Statx_t
	if err := unix.Statx(unix.AT_FDCWD, path, unix.AT_SYMLINK_NOFOLLOW, unix.STATX_BTIME, &x); err != nil {
		return "", err
	}
	if x.Mask&unix.STATX_BTIME == 0 { // a file system that does not record it
		return fmt.Sprintf("device %d", stat.Dev), nil
	}
	return fmt.Sprintf("%d.%d", x.Btime.Sec, x.Btime.Nsec), nil
}
