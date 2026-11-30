package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// isTerminal reports a terminal device; /dev/null or a log device is not one.
func isTerminal(f *os.File) bool {
	_, err := unix.IoctlGetTermios(int(f.Fd()), ioctlReadTermios)
	return err == nil
}
