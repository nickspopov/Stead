//go:build !darwin

package hostfiles

// Quarantine has no equivalent outside macOS.
func Quarantine(string) error { return nil }
