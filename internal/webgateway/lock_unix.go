//go:build unix

package webgateway

import (
	"os"
	"path/filepath"
	"syscall"
)

// lockTokens takes an exclusive flock on <home>/.web-tokens.lock.
func lockTokens(home string) (func(), error) {
	f, err := os.OpenFile(filepath.Join(home, ".web-tokens.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { syscall.Flock(int(f.Fd()), syscall.LOCK_UN); f.Close() }, nil
}
