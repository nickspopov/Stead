//go:build !darwin

package main

import "errors"

func newDefaultBoardWindowDriver(*App) boardWindowDriver {
	return unsupportedBoardWindowDriver{}
}

type unsupportedBoardWindowDriver struct{}

func (unsupportedBoardWindowDriver) supported() bool { return false }
func (unsupportedBoardWindowDriver) open(uint64, string, string, string) error {
	return errors.New("unsupported")
}
func (unsupportedBoardWindowDriver) focus(uint64)                {}
func (unsupportedBoardWindowDriver) setPrefs(uint64, string)     {}
func (unsupportedBoardWindowDriver) setAlwaysOnTop(uint64, bool) {}
func (unsupportedBoardWindowDriver) evalJS(uint64, string)       {}
func (unsupportedBoardWindowDriver) close(uint64)                {}
