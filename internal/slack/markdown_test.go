package slack

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func fenceLines(part string) int {
	n := 0
	for _, line := range strings.Split(part, "\n") {
		if fenceMarker(line) != "" {
			n++
		}
	}
	return n
}

func TestSplitMarkdownLongFenceBalanced(t *testing.T) {
	var code strings.Builder
	for i := 0; code.Len() < 22000; i++ {
		code.WriteString("fmt.Println(\"line of code number\", i) // ñ\n")
	}
	text := "Intro paragraph.\n\n```go\n" + code.String() + "```\n\nClosing paragraph with **bold**.\n" + strings.Repeat("tail words ", 400)
	if n := utf8.RuneCountInString(text); n < 25000 {
		t.Fatalf("fixture too short: %d", n)
	}
	parts := SplitMarkdown(text)
	if len(parts) < 3 {
		t.Fatalf("parts=%d", len(parts))
	}
	var body strings.Builder
	for i, part := range parts {
		if n := utf8.RuneCountInString(part); n > maxMarkdownRunes {
			t.Fatalf("part %d has %d runes", i, n)
		}
		if fenceLines(part)%2 != 0 {
			t.Fatalf("part %d has unbalanced fences:\n%s", i, part[:200])
		}
		for _, line := range strings.Split(part, "\n") {
			if fenceMarker(line) == "" {
				body.WriteString(line + "\n")
			}
		}
	}
	var want strings.Builder
	for _, line := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		if fenceMarker(line) == "" && line != "" {
			want.WriteString(line + "\n")
		}
	}
	if got := strings.ReplaceAll(body.String(), "\n\n", "\n"); got != want.String() {
		t.Fatal("split lost or duplicated content")
	}
	if !strings.HasPrefix(parts[1], "```go\n") {
		t.Fatalf("continuation must reopen the fence with its info string: %q", parts[1][:20])
	}
}

func TestSplitMarkdownPrefersParagraphs(t *testing.T) {
	paragraph := strings.Repeat("word ", 799) + "end."
	text := strings.Join([]string{paragraph, paragraph, paragraph, paragraph}, "\n\n")
	parts := SplitMarkdown(text)
	if len(parts) != 2 {
		t.Fatalf("parts=%d", len(parts))
	}
	for _, part := range parts {
		if !strings.HasSuffix(part, "end.") || !strings.HasPrefix(part, "word") {
			t.Fatalf("split inside a paragraph: ...%q", part[len(part)-20:])
		}
	}
}

func TestSplitMarkdownShortAndEmpty(t *testing.T) {
	if parts := SplitMarkdown("# Title\n\n- item\n"); len(parts) != 1 || parts[0] != "# Title\n\n- item" {
		t.Fatalf("%q", parts)
	}
	if parts := SplitMarkdown(" \n"); len(parts) != 0 {
		t.Fatalf("%q", parts)
	}
	if parts := splitText(""); len(parts) != 1 || parts[0] != "(No text returned.)" {
		t.Fatalf("%q", parts)
	}
	long := strings.Repeat("ω", 2*maxMarkdownRunes+5)
	parts := SplitMarkdown(long)
	if len(parts) != 3 || strings.Join(parts, "") != long {
		t.Fatalf("hard split of one line: %d parts", len(parts))
	}
}

func TestSplitMarkdownLongLineRightAfterFenceOpenerTerminates(t *testing.T) {
	text := "```json\n" + strings.Repeat("a", 12000) + "\n```\n"
	done := make(chan []string, 1)
	go func() { done <- SplitMarkdown(text) }()
	var parts []string
	select {
	case parts = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("SplitMarkdown did not terminate")
	}
	total := 0
	for i, part := range parts {
		if n := utf8.RuneCountInString(part); n > maxMarkdownRunes {
			t.Fatalf("part %d has %d runes", i, n)
		}
		if fenceLines(part)%2 != 0 || !strings.HasPrefix(part, "```json\n") {
			t.Fatalf("part %d fences: %q...", i, part[:20])
		}
		total += strings.Count(part, "a")
	}
	if len(parts) != 2 || total != 12000 {
		t.Fatalf("parts=%d content=%d", len(parts), total)
	}
}

func TestSplitMarkdownOverlongFenceOpenerTerminates(t *testing.T) {
	for _, info := range []int{maxMarkdownRunes - 8, maxMarkdownRunes - 3, maxMarkdownRunes + 50} {
		text := "```" + strings.Repeat("j", info) + "\n" + strings.Repeat("b", 3000) + "\n```\n"
		done := make(chan []string, 1)
		go func() { done <- SplitMarkdown(text) }()
		var parts []string
		select {
		case parts = <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("info=%d: SplitMarkdown did not terminate", info)
		}
		joined := ""
		for i, part := range parts {
			if n := utf8.RuneCountInString(part); n > maxMarkdownRunes {
				t.Fatalf("info=%d part %d has %d runes", info, i, n)
			}
			joined += part
		}
		if strings.Count(joined, "j") != info || strings.Count(joined, "b") != 3000 {
			t.Fatalf("info=%d: content lost or duplicated", info)
		}
	}
}
