// Package emoji maps Slack emoji names to standard emoji characters.
package emoji

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

var (
	// byGlyph maps a glyph without U+FE0F to its canonical name.
	byGlyph = map[string]string{}
	// byName maps every standard name and alias to its glyph.
	byName = map[string]string{}
	// toned holds the glyphs, without U+FE0F, that take a skin tone.
	toned = map[string]bool{}
)

func init() {
	for line := range strings.SplitSeq(table, "\n") {
		fields := strings.Fields(line)
		glyph, names := bare(fields[0]), fields[1:]
		if names[len(names)-1] == "~" {
			toned[glyph] = true
			names = names[:len(names)-1]
		}
		byGlyph[glyph] = names[0]
		for _, name := range names {
			byName[name] = fields[0]
		}
	}
}

// slackName reports whether s reads as a Slack emoji name, custom ones in
// any script included: letters without case or in lower case, digits, non-enclosing marks other than
// variation selectors, and _ + ' -, with an optional skin tone. Emoji
// characters are never part of a name.
func slackName(s string) bool {
	s, tone, toned := strings.Cut(s, "::skin-tone-")
	if toned && (len(tone) != 1 || tone < "2" || tone > "6") {
		return false
	}
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (!unicode.IsLetter(r) || unicode.IsUpper(r) || unicode.IsTitle(r)) && !unicode.IsDigit(r) && !strings.ContainsRune("_+'-", r) &&
			(!unicode.In(r, unicode.Mn, unicode.Mc) || unicode.Is(unicode.Variation_Selector, r))
	})
}

func bare(glyph string) string { return strings.ReplaceAll(glyph, "\uFE0F", "") }

// Normalize returns the Slack name of a reaction given as a standard emoji
// character (with or without U+FE0F, with a skin-tone modifier right after
// the first code point of an emoji that takes one), as a
// Slack name, or as a :name:. A standard character becomes its canonical
// name; a name is kept as given, so custom names pass through. ok is false
// for anything else.
func Normalize(s string) (name string, ok bool) {
	if len(s) > 2 && strings.HasPrefix(s, ":") && strings.HasSuffix(s, ":") {
		s = s[1 : len(s)-1]
	}
	if slackName(s) {
		return s, true
	}
	glyph := bare(s)
	if name, ok = byGlyph[glyph]; ok {
		return name, true
	}
	_, first := utf8.DecodeRuneInString(glyph)
	tone, size := utf8.DecodeRuneInString(glyph[first:])
	if tone < '\U0001F3FB' || tone > '\U0001F3FF' {
		return "", false
	}
	base := glyph[:first] + glyph[first+size:]
	if !toned[base] {
		return "", false
	}
	return byGlyph[base] + "::skin-tone-" + string('2'+tone-'\U0001F3FB'), true
}

// Glyph returns the character of a stored reaction, a Slack name or a
// standard character, or "" when it is not a standard emoji, also for a skin
// tone on an emoji that takes none.
func Glyph(s string) string {
	name, ok := Normalize(s)
	if !ok {
		return ""
	}
	base, tone, _ := strings.Cut(name, "::skin-tone-")
	glyph := byName[base]
	if tone == "" {
		return glyph
	}
	if !toned[bare(glyph)] {
		return ""
	}
	first := len(string([]rune(glyph)[0]))
	return glyph[:first] + string('\U0001F3FB'+rune(tone[0]-'2')) + bare(glyph[first:])
}
