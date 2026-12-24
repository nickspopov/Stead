package proctable

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

func TestListIgnoresUnusableLines(t *testing.T) {
	dir := t.TempDir()
	script := `#!/bin/sh
echo 0 0 Thu Jan 1 00:00:00 2026
echo 1 0 Thu Jan 1 00:00:00 2026
echo 20 1 Thu Jan 1
echo 21 1 Thu Jan 1 00:00:00 2026
`
	if err := os.WriteFile(filepath.Join(dir, "ps"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	table, err := List(context.Background())
	if want := map[int]Process{21: {1, "Thu Jan 1 00:00:00 2026"}}; err != nil || !maps.Equal(table, want) {
		t.Fatal(table, err)
	}
}
