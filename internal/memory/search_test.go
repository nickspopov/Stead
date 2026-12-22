package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSearchReadsBlobsInBoundedBatches(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	// 60 files of 80 000 bytes exceed one batch of blobBatchBytes.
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
	if err != nil || len(matches) != 1 || matches[0].Path != "notes/needle.md" || fmt.Sprint(matches[0].Lines) != "[{1 A NeedLe here}]" {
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
	if matches, err = m.Search(ctx, "BIG-07"); err != nil || len(matches) != 1 || len(matches[0].Lines) != 0 {
		t.Fatalf("path search: %d %v", len(matches), err)
	}
}

func TestSearchValidatesEveryBlob(t *testing.T) {
	ctx := context.Background()
	m := fresh(t)
	commitExternal(t, m, "0/huge.md", []byte(strings.Repeat("x", MaxBlobBytes+1)))
	calls := countGit(t, m)
	if _, err := m.Search(ctx, "commonneedle"); err == nil || !strings.Contains(err.Error(), "safety cap") {
		t.Fatalf("an oversized blob must fail: %v", err)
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

// searchSeed commits files and returns the revision that holds them.
func searchSeed(t *testing.T, m *Memory, files map[string]string) string {
	t.Helper()
	revision, err := m.CommitAt(context.Background(), mustSnapshot(t, m).Revision, files, nil, "seed")
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// searchPlain renders matches as "path [terms] line,line +more" for comparison.
func searchPlain(matches []Match) string {
	var out []string
	for _, match := range matches {
		var lines []string
		for _, line := range match.Lines {
			lines = append(lines, fmt.Sprint(line.Line))
		}
		out = append(out, fmt.Sprintf("%s [%s] %s +%d", match.Path, strings.Join(match.Terms, "|"), strings.Join(lines, ","), match.MoreLines))
	}
	return strings.Join(out, "\n")
}

func TestSearchTerms(t *testing.T) {
	for query, want := range map[string]string{
		" one\ttwo\nthree ":     "one|two|three",
		`"two words" stem`:      "two words|stem",
		`Same same "SAME"`:      "Same",
		`"name": 5" "open word`: `"name":|5"|"open|word`,
		`"" "  "`:               `""|"`,
		"":                      "",
	} {
		var got []string
		for _, term := range searchTerms(query) {
			got = append(got, term.text)
		}
		if strings.Join(got, "|") != want {
			t.Errorf("%q: %q, want %q", query, got, want)
		}
	}
	m := fresh(t)
	var many []string
	for i := range maxSearchTerms + 1 {
		many = append(many, fmt.Sprintf("t%d", i))
	}
	for _, query := range []string{" \n", strings.Join(many, " "), strings.Repeat("x", 4097)} {
		if _, err := m.Search(context.Background(), query); !errors.Is(err, ErrSearchQuery) {
			t.Errorf("query of %d bytes: %v", len(query), err)
		}
	}
	if matches, err := m.Search(context.Background(), strings.Join(many[:maxSearchTerms], " ")); err != nil || matches == nil || len(matches) != 0 {
		t.Errorf("%d terms: %v %v", maxSearchTerms, matches, err)
	}
}

func TestSearchOrdersByDistinctTerms(t *testing.T) {
	m := fresh(t)
	revision := searchSeed(t, m, map[string]string{
		"notes/a.md":      "alpha\nalpha again\nalpha once more\n",
		"notes/b.md":      "beta\n\nthen Alpha\n",
		"notes/c.md":      "alpha beta together\n",
		"notes/gamma.md":  "nothing here\n",
		"notes/other.md":  "unrelated\n",
		"notes/phrase.md": "gam\n",
	})
	for query, want := range map[string]string{
		"alpha BETA gamm": "notes/b.md [alpha|BETA] 1,3 +0\nnotes/c.md [alpha|BETA] 1 +0\nnotes/a.md [alpha] 1,2,3 +0\nnotes/gamma.md [gamm]  +0",
		`"alpha beta"`:    "notes/c.md [alpha beta] 1 +0",
		`"alpha again"`:   "notes/a.md [alpha again] 2 +0",
		// A phrase may span a line break; its line is where it starts.
		"\"beta\n\nthen\"": "notes/b.md [beta\n\nthen] 1 +0",
		"absent":           "",
	} {
		matches, err := m.SearchAt(context.Background(), revision, query)
		if err != nil || searchPlain(matches) != want {
			t.Errorf("%q: %v\n%s\nwant\n%s", query, err, searchPlain(matches), want)
		}
	}
	path, err := m.SearchAt(context.Background(), revision, "gamma")
	if raw, _ := json.Marshal(path); err != nil || string(raw) != `[{"Path":"notes/gamma.md","Terms":["gamma"],"Lines":[]}]` {
		t.Fatalf("path-only match: %s %v", raw, err)
	}
	none, err := m.SearchAt(context.Background(), revision, "absent")
	if raw, _ := json.Marshal(none); err != nil || string(raw) != "[]" {
		t.Fatalf("no match: %s %v", raw, err)
	}
}

func TestSearchFoldsCyrillicAndFindsStems(t *testing.T) {
	// File Reliz.md: capital OTKAT on one line, otkata and zhurnal on the next.
	m := fresh(t)
	revision := searchSeed(t, m, map[string]string{
		"notes/\u0420\u0435\u043b\u0438\u0437.md": "# \u0417\u0430\u043c\u0435\u0442\u043a\u0430\n\n\u041e\u0422\u041a\u0410\u0422 \u043e\u043f\u0438\u0441\u0430\u043d \u043d\u0438\u0436\u0435.\n\u041f\u043e\u0441\u043b\u0435 \u043e\u0442\u043a\u0430\u0442\u0430 \u043f\u0440\u043e\u0432\u0435\u0440\u0438\u0442\u044c \u0436\u0443\u0440\u043d\u0430\u043b.\n",
	})
	matches, err := m.SearchAt(context.Background(), revision, "\u0440\u0435\u043b\u0438\u0437 \u041e\u0442\u043a\u0430\u0442 \u0436\u0443\u0440\u043d\u0430\u043b")
	if err != nil || searchPlain(matches) != "notes/\u0420\u0435\u043b\u0438\u0437.md [\u0440\u0435\u043b\u0438\u0437|\u041e\u0442\u043a\u0430\u0442|\u0436\u0443\u0440\u043d\u0430\u043b] 3,4 +0" || matches[0].Lines[0].Text != "\u041e\u0422\u041a\u0410\u0422 \u043e\u043f\u0438\u0441\u0430\u043d \u043d\u0438\u0436\u0435." {
		t.Fatalf("%v\n%s", err, searchPlain(matches))
	}
}

func TestSearchPicksLinesThatCoverTerms(t *testing.T) {
	m := fresh(t)
	revision := searchSeed(t, m, map[string]string{
		"a.md": strings.Repeat("common\n", 9) + "rare\ncommon and other\r\n" + strings.Repeat("common\n", 3),
	})
	matches, err := m.SearchAt(context.Background(), revision, "common rare other")
	if err != nil || searchPlain(matches[:1]) != "a.md [common|rare|other] 1,2,3,10,11 +9" || matches[0].Lines[4].Text != "common and other" {
		t.Fatalf("%v\n%s", err, searchPlain(matches))
	}
}

func TestSearchClipsLongLinesAroundMatches(t *testing.T) {
	m := fresh(t)
	// U+0130 lowers to a shorter rune, so byte offsets of the lowered text would drift.
	filler := strings.Repeat("\u0130\u0436", 1000)
	revision := searchSeed(t, m, map[string]string{
		"a.md": filler + "FIRST second" + filler + "third\n" + filler + "third\n",
	})
	matches, err := m.SearchAt(context.Background(), revision, "first second third")
	if err != nil || searchPlain(matches[:1]) != "a.md [first|second|third] 1,2 +0" {
		t.Fatalf("%v\n%s", err, searchPlain(matches))
	}
	middle, end := matches[0].Lines[0].Text, matches[0].Lines[1].Text
	if !strings.Contains(middle, "FIRST second") || !strings.HasPrefix(middle, "…") || !strings.HasSuffix(middle, "…") || utf8.RuneCountInString(middle) != maxLineChars+2 {
		t.Errorf("middle excerpt %q", middle)
	}
	if !strings.HasSuffix(end, "third") || !strings.HasPrefix(end, "…") || utf8.RuneCountInString(end) != maxLineChars+1 {
		t.Errorf("end excerpt %q", end)
	}
	long := strings.Repeat("y", 300)
	revision = searchSeed(t, m, map[string]string{"b.md": "head " + long + " tail"})
	if matches, err = m.SearchAt(context.Background(), revision, long); err != nil || matches[0].Lines[0].Text != "…"+long[:maxLineChars]+"…" {
		t.Fatalf("term longer than an excerpt: %+v %v", matches, err)
	}
}

func TestSearchCountsOverlappingPhrases(t *testing.T) {
	m := fresh(t)
	revision := searchSeed(t, m, map[string]string{"a.md": strings.Repeat("zz\n", 8)})
	matches, err := m.SearchAt(context.Background(), revision, "\"zz\nzz\"")
	if err != nil || searchPlain(matches) != "a.md [zz\nzz] 1,2,3,4,5 +2" {
		t.Fatalf("%v\n%s", err, searchPlain(matches))
	}
}

func TestSearchShowsEveryTermOfLongLines(t *testing.T) {
	m := fresh(t)
	dots := func(n int) string { return strings.Repeat(".", n) }
	revision := searchSeed(t, m, map[string]string{
		"near.md":  dots(300) + "xdeploy" + dots(180) + "xrollback" + dots(300),
		"later.md": "xdeploy" + dots(900) + "xrollback" + dots(200) + "xdeploy" + dots(300),
		"far.md":   "xdeploy" + dots(300) + "xrollback\nxdeploy\n",
	})
	matches, err := m.SearchAt(context.Background(), revision, "xdeploy xrollback")
	if err != nil || searchPlain(matches) != "far.md [xdeploy|xrollback] 1,1,2 +0\nlater.md [xdeploy|xrollback] 1 +0\nnear.md [xdeploy|xrollback] 1 +0" {
		t.Fatalf("%v\n%s", err, searchPlain(matches))
	}
	if first, second := matches[0].Lines[0].Text, matches[0].Lines[1].Text; !strings.HasPrefix(first, "xdeploy") || !strings.HasSuffix(second, "xrollback") {
		t.Errorf("far excerpts %q %q", first, second)
	}
	for _, match := range matches[1:] {
		if text := match.Lines[0].Text; !strings.Contains(text, "xdeploy") || !strings.Contains(text, "xrollback") {
			t.Errorf("%s: %q", match.Path, text)
		}
	}
}

func TestSearchFailsWhenOnePathExceedsTheResult(t *testing.T) {
	if _, err := boundMatches([]Match{{Path: strings.Repeat("<", searchResultBytes/6)}}); err == nil {
		t.Fatal("oversized first match returned")
	}
}

func TestSearchBoundsFilesAndBytes(t *testing.T) {
	m := fresh(t)
	files := map[string]string{"z/best.md": "common word"}
	for i := range MaxSearchFiles + 2 {
		files[fmt.Sprintf("notes/n%02d.md", i)] = "common\n"
	}
	revision := searchSeed(t, m, files)
	matches, err := m.SearchAt(context.Background(), revision, "common word")
	if err != nil || len(matches) != MaxSearchFiles || matches[0].Path != "z/best.md" || matches[49].Path != "notes/n48.md" || matches[49].MoreFiles != 3 || matches[48].MoreFiles != 0 {
		t.Fatalf("file bound: %v\n%s", err, searchPlain(matches))
	}
	// Every "<" takes six bytes in JSON, so 50 files of full lines do not fit.
	files = map[string]string{}
	for i := range MaxSearchFiles {
		files[fmt.Sprintf("esc/%02d.md", i)] = strings.Repeat(strings.Repeat("<", 300)+"\n", 6)
	}
	revision = searchSeed(t, m, files)
	matches, err = m.SearchAt(context.Background(), revision, "<")
	raw, _ := json.Marshal(matches)
	last := len(matches) - 1
	if err != nil || len(raw) > searchResultBytes || len(raw) < searchResultBytes-10_000 || matches[last].MoreFiles != MaxSearchFiles-len(matches) || matches[last].MoreLines != 1 {
		t.Fatalf("byte bound: %d files, %d bytes, %v", len(matches), len(raw), err)
	}
}

func BenchmarkSearch150(b *testing.B) {
	m := benchMemory(b, 150, 12)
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
