package hostfiles

import (
	"time"

	"golang.org/x/sys/unix"
)

// Quarantine marks a staged copy as downloaded (QuarantineAttr).
func Quarantine(path string) error {
	return unix.Setxattr(path, QuarantineAttr, quarantineValue(time.Now()), 0)
}
