package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func searchAll(t *testing.T, m *Memory, revision, query string) [][]Match {
	t.Helper()
	var pages [][]Match
	next := ""
	for {
		page, err := m.SearchPage(context.Background(), Pinned(revision), query, next)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(page)
		if err != nil || len(raw) > searchPageBytes {
			t.Fatalf("page of %d bytes: %v", len(raw), err)
		}
		pages = append(pages, page)
		for _, match := range page[:max(len(page)-1, 0)] {
			if match.Next != "" {
				t.Fatalf("Next before the last match: %s", match.Path)
			}
		}
		if len(page) == 0 || page[len(page)-1].Next == "" {
			return pages
		}
		next = page[len(page)-1].Next
	}
}

func pagePaths(pages [][]Match) [][]string {
	var out [][]string
	for _, page := range pages {
		var paths []string
		for _, match := range page {
			paths = append(paths, match.Path)
		}
		out = append(out, paths)
	}
	return out
}

func TestSearchPageEmptyIsListAndQueryIsLiteral(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	if err := m.Write(ctx, "notes/pair.md", "alpha appears here\nand beta appears later\n", "pair"); err != nil {
		t.Fatal(err)
	}
	revision := mustSnapshot(t, m).Revision
	page, err := m.SearchPage(ctx, Pinned(revision), "alpha beta", "")
	if raw, _ := json.Marshal(page); err != nil || string(raw) != "[]" {
		t.Fatalf("non-adjacent words: %s %v", raw, err)
	}
	if page, err = m.SearchAt(ctx, revision, "alpha beta"); err != nil || page == nil || len(page) != 0 {
		t.Fatalf("SearchAt empty: %#v %v", page, err)
	}
	if page, err = m.SearchPage(ctx, Pinned(revision), " HERE\nAND ", ""); err != nil || len(page) != 1 || page[0].Next != "" {
		t.Fatalf("adjacent words: %+v %v", page, err)
	}
}

func TestSearchPageBoundsCountAndCharacters(t *testing.T) {
	m := fresh(t)
	var want []string
	files := map[string]string{}
	for i := 0; i < MaxSearchMatches+2; i++ {
		want = append(want, fmt.Sprintf("notes/n%02d.md", i))
		files[want[i]] = "common word\n"
	}
	if _, err := m.CommitAt(context.Background(), mustSnapshot(t, m).Revision, files, nil, "seed"); err != nil {
		t.Fatal(err)
	}
	revision := mustSnapshot(t, m).Revision
	got := pagePaths(searchAll(t, m, revision, "common"))
	if len(got) != 2 || len(got[0]) != MaxSearchMatches || strings.Join(append(got[0], got[1]...), " ") != strings.Join(want, " ") {
		t.Fatalf("count pages: %v", got)
	}
	if _, err := m.SearchAt(context.Background(), revision, "common"); err == nil || !strings.Contains(err.Error(), "narrow the query") {
		t.Fatalf("SearchAt returned one page of more: %v", err)
	}
	m = fresh(t)
	for i := 0; i < 4; i++ {
		commitExternal(t, m, fmt.Sprintf("big/%d.md", i), []byte("needle "+strings.Repeat("x", 19000)))
	}
	if got = pagePaths(searchAll(t, m, mustSnapshot(t, m).Revision, "needle")); fmt.Sprint(got) != "[[big/0.md big/1.md big/2.md] [big/3.md]]" {
		t.Fatalf("character pages: %v", got)
	}
}

func TestSearchPageBoundsEscapedJSON(t *testing.T) {
	m := fresh(t)
	// Each file is 20 000 characters that JSON escapes to six bytes each, so a
	// first match alone is about 120 KiB and no two fit one page.
	for _, name := range []string{"a", "b", "c"} {
		commitExternal(t, m, "esc/"+name+".md", []byte(strings.Repeat("<", MaxFileChars)))
	}
	pages := searchAll(t, m, mustSnapshot(t, m).Revision, "esc/")
	if got := pagePaths(pages); fmt.Sprint(got) != "[[esc/a.md] [esc/b.md] [esc/c.md]]" {
		t.Fatalf("escaped pages: %v", got)
	}
	if pages[0][0].Text != strings.Repeat("<", MaxFileChars) {
		t.Fatal("first match not complete")
	}
}

func TestSearchPageNextBindsQueryAndRevision(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	files := map[string]string{}
	for i := 0; i < MaxSearchMatches+1; i++ {
		files[fmt.Sprintf("notes/n%02d.md", i)] = "common word\n"
	}
	if _, err := m.CommitAt(ctx, mustSnapshot(t, m).Revision, files, nil, "seed"); err != nil {
		t.Fatal(err)
	}
	first := mustSnapshot(t, m).Revision
	page, err := m.SearchPage(ctx, Pinned(first), "Common", "")
	if err != nil || len(page) != MaxSearchMatches {
		t.Fatalf("first page: %d %v", len(page), err)
	}
	next := page[len(page)-1].Next
	changed := Pinned(first).Wrote("later", "notes/later.md", "common later")
	if _, err := m.SearchPage(ctx, changed, "common", next); err == nil {
		t.Fatal("accepted cursor from before a same-step write")
	}
	if page, err = m.SearchPage(ctx, Pinned(first), " COMMON ", next); err != nil || len(page) != 1 || page[0].Path != "notes/n50.md" {
		t.Fatalf("same normalized query: %+v %v", page, err)
	}
	if err = m.Write(ctx, "notes/later.md", "common later\n", "later"); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string][3]string{
		"other query":    {first, "word", next},
		"other revision": {mustSnapshot(t, m).Revision, "common", next},
		"not a token":    {first, "common", "not-a-token"},
	} {
		if _, err = m.SearchPage(ctx, Pinned(call[0]), call[1], call[2]); err == nil || !strings.Contains(err.Error(), "search again") {
			t.Fatalf("%s: %v", name, err)
		}
	}
}
