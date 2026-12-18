package main

import (
	"strings"
	"testing"
)

// Destinations in these fixtures contain "hidden" so a leak is easy to spot.
func TestPreviewTextMarkdown(t *testing.T) {
	for _, tc := range []struct {
		in        string
		truncated bool
		want      string
	}{
		{"# Heading\n\nFirst **bold** _it_ ~~old~~ `code`.\n\nSecond", false, "Heading First bold it old code. Second"},
		{"Setext\n===\nbody\n\n> quoted\n\n---\n\nend", false, "Setext body quoted \u2e3b end"},
		{"- one\n- two\n  - nested\n\n1. a\n2. b", false, "one two nested a b"},
		{"```go\nfunc main() {\n\treturn\n}\n```\nafter", false, "func main() { return } after"},
		{"| a | b |\n|---|---|\n| c | d |", false, "a b c d"},
		{"Line one\nline two  \nthree\\\nfour", false, "Line one line two three four"},
		{"See [the report](https://hidden.example/r) and ![chart](/hidden/c.png).", false, "See the report and chart."},
		{"[report](https://report.example/hidden) [title](/hidden \"Tip\")", false, "report title"},
		{"Ref [text][r], [r] and [Short].\n\n[r]: /hidden/path \"T\"\n[short]: <hidden path>", false, "Ref text, r and Short."},
		{"See https://visible.example/" + strings.Repeat("a", 65) + "/hidden", false, "See [link]"},
		{"Visible <https://visible.example/a> and https://visible.example/b", false, "Visible https://visible.example/a and https://visible.example/b"},
		{"&amp; &copy; &#x41; \\*not em\\*", false, "& \u00a9 A *not em*"},
		{"\u041f\u0440\u0438\u0432\u0435\u0442, **\u043c\u0438\u0440** \U0001F44B\U0001F3FD", false, "\u041f\u0440\u0438\u0432\u0435\u0442, \u043c\u0438\u0440 \U0001F44B\U0001F3FD"},
		{"Cafe\u0301 \u00e9", false, "Caf\u00e9 \u00e9"},
		{"Done. See [log](https://hidden.example/l", true, "Done. See…"},
		{"Done. See [log](/hidden/l", true, "Done. See…"},
		{"Done [a](/hidden/a) [b][r]\n\n[r]: /hidden/b \"ti", true, ""},
		{"Done [a](/hidden/a) ", true, "Done a…"},
		{"Done. \U0001F469\u200D", true, "Done.…"},
		{"[a](/hidden/a", false, ""},
		{"", false, ""},
		{"\x00\xff", false, "\ufffd\ufffd"},
	} {
		if got := previewText(tc.in, tc.truncated); got != tc.want {
			t.Errorf("previewText(%q, %v) = %q, want %q", tc.in, tc.truncated, got, tc.want)
		}
	}
}

func TestPreviewTitle(t *testing.T) {
	for in, want := range map[string]string{
		"## Release [notes](/hidden)\n\nBody text": "Release notes",
		"\n\n  plain   title  ":                    "plain title",
		"fix __init__.py loader":                   "fix __init__.py loader",
		"   \n\t":                                  "",
		"[x](/hidden":                              "",
	} {
		if got := previewTitle(in); got != want {
			t.Errorf("previewTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPreviewReferenceOutsideSocketLimit(t *testing.T) {
	const destination = "https://hidden.example/SECRET"
	label := "See [report][" + destination + "]"
	source := label + "\n\n" + strings.Repeat("details ", 2400) + "\n\n[" + destination + "]: " + destination
	if !strings.HasPrefix(previewText(source, false), "See report") {
		t.Fatal("reference link lost its label")
	}
	for _, got := range []string{previewText(source[:16384], true), previewTitle(label), previewTitle(label[:24])} {
		if strings.Contains(got, "hidden") {
			t.Fatalf("unresolved destination in preview: %q", got)
		}
	}
}
