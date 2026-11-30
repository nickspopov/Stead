package tui

import (
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
)

// clean makes untrusted transcript, shell and memory text safe to draw:
// escape sequences are removed, tabs become spaces and every other control
// character is shown as U+FFFD so it cannot move the cursor or retitle the
// terminal.
func clean(s string) string {
	s = ansi.Strip(s)
	if !strings.ContainsFunc(s, func(r rune) bool { return r != '\n' && unicode.IsControl(r) }) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\n':
			b.WriteRune(r)
		case r == '\t':
			b.WriteString("    ")
		case r == '\r':
		case unicode.IsControl(r):
			b.WriteRune('\uFFFD')
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// line returns s cleaned and collapsed to one line, cut to width cells.
func line(s string, width int) string {
	s = strings.Join(strings.Fields(clean(s)), " ")
	return cut(s, width)
}

func cut(s string, width int) string {
	if width <= 0 {
		return ""
	}
	return ansi.Truncate(s, width, "…")
}

// pad cuts or right-pads s to exactly width cells.
func pad(s string, width int) string {
	s = cut(s, width)
	if gap := width - ansi.StringWidth(s); gap > 0 {
		s += strings.Repeat(" ", gap)
	}
	return s
}

// wrap breaks cleaned text into lines no wider than width cells.
func wrap(s string, width int) []string {
	if width <= 0 {
		return nil
	}
	return strings.Split(ansi.Wrap(clean(s), width, ""), "\n")
}
