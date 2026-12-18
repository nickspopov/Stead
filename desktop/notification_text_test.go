package main

import (
	"strings"
	"testing"

	"github.com/rivo/uniseg"
)

func TestOneLine(t *testing.T) {
	for in, want := range map[string]string{
		" a\t\r\n b\u00a0\u2003c ":                "a b c",
		"x\x07y\x1bz":                             "x y z",
		"left\u202eright\u2066\ufeff":             "leftright",
		"\U0001F469\u200D\U0001F4BB \u0627\u200C": "\U0001F469\u200D\U0001F4BB \u0627\u200C",
		"\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F": "\U0001F3F4\U000E0067\U000E0062\U000E0065\U000E006E\U000E0067\U000E007F",
	} {
		if got := oneLine(in); got != want {
			t.Errorf("oneLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCapGraphemes(t *testing.T) {
	family := "\U0001F468\u200D\U0001F469\u200D\U0001F467"
	accent := "e\u0301"
	for _, tc := range []struct {
		in    string
		limit int
		more  bool
		want  string
	}{
		{"abc", 3, false, "abc"},
		{"abcd", 3, false, "ab…"},
		{"abc", 3, true, "ab…"},
		{"ab", 3, true, "ab…"},
		{"a  bcd", 3, false, "a…"},
		{strings.Repeat(family, 4), 3, false, family + family + "…"},
		{strings.Repeat(accent, 3), 3, false, strings.Repeat(accent, 3)},
		{strings.Repeat(accent, 4), 3, false, accent + accent + "…"},
		{"", 3, true, ""},
	} {
		if got := capGraphemes(tc.in, tc.limit, tc.more); got != tc.want {
			t.Errorf("capGraphemes(%q, %d, %v) = %q, want %q", tc.in, tc.limit, tc.more, got, tc.want)
		}
	}
}

func TestDropOpenTail(t *testing.T) {
	for in, want := range map[string]string{
		"done [a](b) and `c`":       "done [a](b) and `c`",
		"see [label](https://exa":   "see ",
		"see [label](/private/pa":   "see ",
		"see [lab":                  "see ",
		"see <https://exa":          "see ",
		"run `cmd --to":             "run ",
		"[a](b)\nnext [c](d":        "[a](b)\nnext ",
		"[multi\nline](/private/pa": "",
		"[a](b) [c](d) [e](":        "[a](b) [c](d) ",
	} {
		if got := dropOpenTail(in); got != want {
			t.Errorf("dropOpenTail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPreviewLengths(t *testing.T) {
	long := strings.Repeat("\u0436\u0451\u0301 ", 300)
	if _, ok := markdownPlain("x"); !ok {
		if got := previewText(long, false); got != "" {
			t.Fatalf("previewText without a parser = %q", got)
		}
		return
	}
	text, title := previewText(long, false), previewTitle(long)
	if n := uniseg.GraphemeClusterCount(text); n != previewTextGraphemes || !strings.HasSuffix(text, "…") {
		t.Errorf("previewText has %d graphemes: %q", n, text)
	}
	if n := uniseg.GraphemeClusterCount(title); n > previewTitleGraphemes || !strings.HasSuffix(title, "…") {
		t.Errorf("previewTitle has %d graphemes: %q", n, title)
	}
}
