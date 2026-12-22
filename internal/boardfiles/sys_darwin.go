package boardfiles

import (
	"fmt"
	"syscall"

	"golang.org/x/sys/unix"
)

// renameExclusive renames in one step and fails if the new name exists.
func renameExclusive(fromFD int, from string, toFD int, to string) error {
	return unix.RenameatxNp(fromFD, from, toFD, to, unix.RENAME_EXCL)
}

func birth(_ string, stat *syscall.Stat_t) (string, error) {
	return fmt.Sprintf("%d.%d", stat.Birthtimespec.Sec, stat.Birthtimespec.Nsec), nil
}
