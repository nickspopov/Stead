package slack

import (
	"strings"
	"unicode/utf8"
)

// maxMarkdownRunes keeps each part under Slack's 12,000-character markdown_text limit.
const maxMarkdownRunes = 11000

// SplitMarkdown splits standard Markdown into parts of at most maxMarkdownRunes runes.
// It prefers paragraph boundaries and never leaves a fenced code block open across parts:
// a block that must be split is closed at the end of one part and reopened in the next.
func SplitMarkdown(text string) []string {
	var parts []string
	for utf8.RuneCountInString(text) > maxMarkdownRunes {
		cut, fence := markdownCut(text)
		// Reopening the fence must leave net progress and room for its body; otherwise cut
		// plainly by runes without synthetic fence wrapping.
		if fence.open != "" && (cut <= len(fence.open)+1 || utf8.RuneCountInString(fence.open)+1+reserve(fence) >= maxMarkdownRunes) {
			cut, fence = runeOffset(text, maxMarkdownRunes), fenceState{}
		}
		head := strings.TrimRight(text[:cut], "\n")
		text = text[cut:]
		if fence.open != "" {
			head += "\n" + fence.marker
			text = fence.open + "\n" + text
		}
		if strings.TrimSpace(head) != "" {
			parts = append(parts, head)
		}
	}
	if text = strings.TrimRight(text, "\n"); strings.TrimSpace(text) != "" {
		parts = append(parts, text)
	}
	return parts
}

type fenceState struct{ open, marker string }

// fenceMarker returns the backtick or tilde run that opens or closes a fence on line.
func fenceMarker(line string) string {
	trimmed := strings.TrimLeft(line, " ")
	if len(line)-len(trimmed) > 3 || len(trimmed) < 3 || (trimmed[0] != '`' && trimmed[0] != '~') {
		return ""
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == trimmed[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return trimmed[:n]
}

// markdownCut returns the byte offset of the best break within the first part and the
// fence that is open at that offset.
func markdownCut(text string) (int, fenceState) {
	type candidate struct {
		offset, runes, priority int
		fence                   fenceState
	}
	var candidates []candidate
	var fence fenceState
	// body is the offset just after the current fence opener. A cut there inside the
	// fence consumes no content once the opener is repeated, so it is not a candidate.
	offset, runes, previousBlank, body := 0, 0, false, 0
	hardOffset, hardFence := -1, fenceState{}
	for offset < len(text) && runes <= maxMarkdownRunes {
		end := strings.IndexByte(text[offset:], '\n')
		if end < 0 {
			end = len(text) - offset
		} else {
			end++
		}
		line := strings.TrimRight(text[offset:offset+end], "\n")
		marker := fenceMarker(line)
		opening := fence.open == "" && marker != ""
		if offset > 0 {
			priority := 1
			if fence.open != "" {
				priority = 0
			} else if previousBlank || opening {
				priority = 2
			}
			if runes+reserve(fence) <= maxMarkdownRunes && (fence.open == "" || offset > body) {
				candidates = append(candidates, candidate{offset, runes, priority, fence})
			}
		}
		lineRunes := utf8.RuneCountInString(text[offset : offset+end])
		if runes+lineRunes+reserve(fence) > maxMarkdownRunes && hardOffset < 0 {
			// Hard cut inside an overlong line, at a rune boundary.
			hardOffset, hardFence = offset+runeOffset(text[offset:offset+end], maxMarkdownRunes-reserve(fence)-runes), fence
		}
		switch {
		case opening:
			fence = fenceState{open: strings.TrimLeft(line, " "), marker: marker}
			body = offset + end
		case fence.open != "" && marker != "" && marker[0] == fence.marker[0] && len(marker) >= len(fence.marker) && strings.TrimSpace(line) == marker:
			fence = fenceState{}
			previousBlank = true // a closed block is a paragraph boundary
			offset += end
			runes += lineRunes
			continue
		}
		previousBlank = fence.open == "" && strings.TrimSpace(line) == ""
		offset += end
		runes += lineRunes
	}
	best := -1
	for i, c := range candidates {
		if c.runes < maxMarkdownRunes/2 {
			continue
		}
		if best < 0 || c.priority >= candidates[best].priority {
			best = i
		}
	}
	if best < 0 && len(candidates) > 0 {
		best = len(candidates) - 1
	}
	if best >= 0 {
		return candidates[best].offset, candidates[best].fence
	}
	return hardOffset, hardFence
}

func reserve(f fenceState) int {
	if f.open == "" {
		return 0
	}
	return utf8.RuneCountInString(f.marker) + 1
}

// runeOffset returns the byte offset after the first n runes of s (or len(s)).
func runeOffset(s string, n int) int {
	offset := 0
	for i := 0; i < n && offset < len(s); i++ {
		_, size := utf8.DecodeRuneInString(s[offset:])
		offset += size
	}
	return offset
}
