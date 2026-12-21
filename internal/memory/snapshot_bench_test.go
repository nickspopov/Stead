package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// benchMemory builds a repository of count files: 10 root files and the rest
// nested, spread over topics directories.
func benchMemory(b *testing.B, count, topics int) *Memory {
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
	for i := 0; i < count-3; i++ {
		path := fmt.Sprintf("notes/topic-%d/file-%d.md", i%topics, i)
		if i < 7 {
			path = fmt.Sprintf("root-%d.md", i)
		}
		target := filepath.Join(m.root, filepath.FromSlash(path))
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			b.Fatal(err)
		}
		if err = os.WriteFile(target, []byte(strings.Repeat(fmt.Sprintf("line %d\n", i), 40)), 0600); err != nil {
			b.Fatal(err)
		}
	}
	if _, err = m.command(ctx, nil, nil, "add", "-A"); err != nil {
		b.Fatal(err)
	}
	if _, err = m.command(ctx, nil, nil, "-c", "maintenance.auto=false", "commit", "-m", "bench fixture"); err != nil {
		b.Fatal(err)
	}
	return m
}

func BenchmarkSnapshot150Cold(b *testing.B) {
	benchCold(b, benchMemory(b, 150, 12))
}

// The listing of 5,000 files folds, so most of them must stay unread.
func BenchmarkSnapshot5000Cold(b *testing.B) {
	benchCold(b, benchMemory(b, 5000, 100))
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

func BenchmarkSnapshot150Warm(b *testing.B) { benchWarm(b, benchMemory(b, 150, 12)) }

func BenchmarkSnapshot5000Warm(b *testing.B) { benchWarm(b, benchMemory(b, 5000, 100)) }

func benchWarm(b *testing.B, m *Memory) {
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
