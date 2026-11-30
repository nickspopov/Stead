//go:build darwin

package mcp

import (
	"runtime"
	"syscall"
	"unsafe"
)

// observeStdioExit leaves the direct child waitable. Its unreaped PID pins the
// process-group identity until the runner has sent its final cleanup signal.
func observeStdioExit(pid int) error {
	var info [128]byte // Darwin siginfo_t; no field decoding needed.
	for {
		_, _, errno := syscall.Syscall6(syscall.SYS_WAITID, 1, uintptr(pid), uintptr(unsafe.Pointer(&info[0])), 0x04|0x20, 0, 0)
		runtime.KeepAlive(&info)
		if errno == syscall.EINTR {
			continue
		}
		if errno != 0 {
			return errno
		}
		return nil
	}
}
