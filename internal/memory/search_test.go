package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchReadsBlobsInBoundedBatches(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	// 60 files of 80 000 bytes exceed one batch of searchBatchBytes.
	big := strings.Repeat("𝄞", MaxFileChars)
	for i := 0; i < 60; i++ {
		target := filepath.Join(m.root, "notes", fmt.Sprintf("big-%02d.md", i))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(big), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := m.command(ctx, nil, nil, "add", "notes"); err != nil {
		t.Fatal(err)
	}
	commitExternal(t, m, "notes/needle.md", []byte("A NeedLe here\n"))
	calls := countGit(t, m)
	matches, err := m.Search(ctx, "needle")
	if err != nil || len(matches) != 1 || matches[0].Path != "notes/needle.md" || matches[0].Text != "A NeedLe here\n" {
		t.Fatalf("content search: %+v %v", matches, err)
	}
	batches := 0
	for _, c := range calls() {
		if strings.HasPrefix(c, "cat-file --batch") {
			batches++
		} else if strings.HasPrefix(c, "cat-file") && !strings.HasPrefix(c, "cat-file -t") {
			t.Fatalf("unexpected per-blob read: %v", c)
		}
	}
	if batches != 2 {
		t.Fatalf("want two bounded batches, got %d", batches)
	}
	if matches, err = m.Search(ctx, "BIG-07"); err != nil || len(matches) != 1 || matches[0].Text != big {
		t.Fatalf("path search: %d %v", len(matches), err)
	}
}

func TestSearchKeepsErrorOrder(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	for i := 0; i < 4; i++ {
		if err := m.Write(ctx, fmt.Sprintf("a/%d.md", i), "commonneedle"+strings.Repeat("x", MaxFileChars-12), "limit"); err != nil {
			t.Fatal(err)
		}
	}
	commitExternal(t, m, "z/huge.md", []byte(strings.Repeat("x", MaxBlobBytes+1)))
	if _, err := m.Search(ctx, "commonneedle"); err == nil || !strings.Contains(err.Error(), "narrow the query") {
		t.Fatalf("an earlier result limit must win over a later oversized blob: %v", err)
	}
	commitExternal(t, m, "0/huge.md", []byte(strings.Repeat("x", MaxBlobBytes+1)))
	calls := countGit(t, m)
	if _, err := m.Search(ctx, "commonneedle"); err == nil || !strings.Contains(err.Error(), "safety cap") {
		t.Fatalf("an earlier oversized blob must fail first: %v", err)
	}
	for _, c := range calls() {
		if strings.HasPrefix(c, "cat-file --batch") {
			t.Fatalf("oversized blob must be rejected from tree size before reading: %v", c)
		}
	}
	commitExternal(t, m, "0/huge.md", []byte("nul\x00"))
	if _, err := m.Search(ctx, "unrelated"); err == nil || !strings.Contains(err.Error(), "without NUL") {
		t.Fatalf("every blob must be validated, matching or not: %v", err)
	}
}

func BenchmarkSearch150(b *testing.B) {
	m := benchMemory(b, 12, "")
	ctx := context.Background()
	revision, err := m.revision(ctx)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if matches, err := m.SearchAt(ctx, revision, "LINE 14"); err != nil || len(matches) == 0 {
			b.Fatal(len(matches), err)
		}
	}
}
