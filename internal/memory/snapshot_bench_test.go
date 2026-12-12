package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// benchMemory builds a 150-file repository: 10 root files and 140 deferred
// files spread over topics directories, each opening with header.
func benchMemory(b *testing.B, topics int, header string) *Memory {
	b.Helper()
	ctx := context.Background()
	dir, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	m, err := Open(filepath.Join(dir, "memory"))
	if err != nil {
		b.Fatal(err)
	}
	if err = m.Init(ctx); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < 150-3; i++ {
		path := fmt.Sprintf("notes/topic-%d/file-%d.md", i%topics, i)
		if i < 7 {
			path = fmt.Sprintf("root-%d.md", i)
		}
		target := filepath.Join(m.root, filepath.FromSlash(path))
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			b.Fatal(err)
		}
		if err = os.WriteFile(target, []byte(header+strings.Repeat(fmt.Sprintf("line %d\n", i), 40)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	if _, err = m.command(ctx, nil, nil, "add", "-A"); err != nil {
		b.Fatal(err)
	}
	if _, err = m.command(ctx, nil, nil, "commit", "-m", "bench fixture"); err != nil {
		b.Fatal(err)
	}
	return m
}

func BenchmarkSnapshot150Cold(b *testing.B) {
	benchCold(b, benchMemory(b, 12, ""))
}

// Groups of seven files are listed individually, so every deferred file is read for its description.
func BenchmarkSnapshot150DescribedCold(b *testing.B) {
	benchCold(b, benchMemory(b, 20, "---\ndescription: Open when benchmarking\n---\n"))
}

func benchCold(b *testing.B, m *Memory) {
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		cold, err := Open(m.root)
		if err != nil {
			b.Fatal(err)
		}
		if _, err = cold.Snapshot(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSnapshot150Warm(b *testing.B) {
	m := benchMemory(b, 12, "")
	if _, err := m.Snapshot(context.Background()); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := m.Snapshot(context.Background()); err != nil {
			b.Fatal(err)
		}
	}
}
