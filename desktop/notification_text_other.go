//go:build !darwin

package main

func previewsSupported() bool { return false }

// Without Foundation's Markdown parser there is no safe plain text.
func markdownPlain(raw string) (string, bool) { return "", false }
