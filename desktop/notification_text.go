package main

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/rivo/uniseg"
)

const (
	previewTextGraphemes  = 180
	previewTitleGraphemes = 64
)

// The chat renderer shortens long URLs. Do not expose a hidden middle
// (often a token) in Notification Center. Link labels are already plain.
var longPreviewURL = regexp.MustCompile(`(?i)https?://[^\s]{53,}`)

// previewText turns a Markdown message into one line of plain text of at most
// 180 graphemes, ellipsis included. truncated says raw is only the start of
// the message. It returns "" when the text cannot be shown safely.
func previewText(raw string, truncated bool) string {
	blocks := previewBlocks(raw, truncated)
	if blocks == nil {
		return ""
	}
	return capGraphemes(oneLine(strings.Join(blocks, " ")), previewTextGraphemes, truncated)
}

// Titles are plain labels. A derived title can be the first line of Markdown;
// do not show unresolved destinations even if the rest of the line was cut.
func previewTitle(raw string) string {
	if !hasDestination(raw) {
		return capGraphemes(oneLine(raw), previewTitleGraphemes, false)
	}
	blocks := previewBlocks(raw, false)
	if blocks == nil {
		return ""
	}
	return capGraphemes(oneLine(blocks[0]), previewTitleGraphemes, false)
}

func hasDestination(s string) bool {
	return strings.Contains(s, "](") || strings.Contains(s, "][") || strings.Contains(s, "]:")
}

// previewBlocks returns the non-empty blocks of plain text, or nil.
func previewBlocks(raw string, truncated bool) []string {
	raw = strings.ToValidUTF8(raw, "\uFFFD")
	raw = strings.NewReplacer("\x00", "\uFFFD", "\u2028", "\n", "\u2029", "\n").Replace(raw)
	if truncated {
		// The socket bounds text by bytes at a rune boundary. Its last
		// grapheme may still be incomplete, even if Markdown later removes
		// most of the prefix (for example a long link destination).
		g := uniseg.NewGraphemes(raw)
		last := 0
		for g.Next() {
			last, _ = g.Positions()
		}
		raw = dropOpenTail(raw[:last])
	}
	plain, ok := markdownPlain(raw)
	// Link syntax that survived parsing would show its destination.
	if !ok || hasDestination(plain) {
		return nil
	}
	var blocks []string
	for _, b := range strings.Split(plain, "\u2029") {
		if oneLine(b) != "" {
			blocks = append(blocks, b)
		}
	}
	return blocks
}

// dropOpenTail cuts the last line of a truncated message before a link,
// autolink or code span that the cut left open, so its destination never
// reaches the parser as text.
func dropOpenTail(raw string) string {
	line := strings.LastIndexByte(raw, '\n') + 1
	for i := line; i < len(raw); i++ {
		var closer string
		switch raw[i] {
		case '[':
			closer = "]"
		case '<':
			closer = ">"
		case '`':
			closer = "`"
		case '(':
			if i > line && raw[i-1] == ']' {
				closer = ")"
			}
		}
		if closer == "" {
			continue
		}
		end := strings.Index(raw[i+1:], closer)
		if end < 0 {
			if j := strings.LastIndexByte(raw[:i], '['); raw[i] == '(' && j >= 0 {
				i = j
			}
			return raw[:i]
		}
		if raw[i] != '(' {
			i += end + 1
		}
	}
	return raw
}

// oneLine turns every run of whitespace and control characters into one
// space and drops invisible format characters, keeping the joiners that
// emoji and some scripts need.
func oneLine(s string) string {
	var b strings.Builder
	space := false
	for _, r := range s {
		switch {
		case unicode.IsSpace(r) || unicode.IsControl(r):
			space = b.Len() > 0
			continue
		case unicode.Is(unicode.Cf, r) && r != '\u200C' && r != '\u200D' && (r < 0xE0020 || r > 0xE007F):
			continue
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// capGraphemes keeps at most limit graphemes of s, ending with an ellipsis
// when s is cut or more follows.
func capGraphemes(s string, limit int, more bool) string {
	s = longPreviewURL.ReplaceAllString(s, "[link]")
	state, rest, kept := -1, s, 0
	for rest != "" && kept < limit-1 {
		_, rest, _, state = uniseg.FirstGraphemeClusterInString(rest, state)
		kept++
	}
	if !more && uniseg.GraphemeClusterCount(rest) <= 1 {
		return s
	}
	head := strings.TrimRightFunc(s[:len(s)-len(rest)], unicode.IsSpace)
	if head == "" {
		return ""
	}
	return head + "…"
}
