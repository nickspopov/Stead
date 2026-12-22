package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxSearchFiles = 50
	MaxSearchLines = 5 // per file
	maxSearchTerms = 64
	maxLineChars   = 240
	// searchResultBytes bounds a result as JSON, below the kernel's 256 KiB
	// host result cap. Only text that JSON escapes heavily, or very long paths,
	// reach it before MaxSearchFiles.
	searchResultBytes = 192 << 10
)

// ErrSearchQuery reports a query that no search can run.
var ErrSearchQuery = errors.New("search query must have 1 to 64 terms and at most 4096 bytes")

// Match is a committed Markdown file whose path or text contains a term.
type Match struct {
	Path  string
	Terms []string // the query's terms found in the path or text
	Lines []MatchLine
	// MoreLines counts matching lines that Lines leaves out.
	MoreLines int `json:",omitempty"`
	// MoreFiles, set only on the last match, counts matching files after it.
	MoreFiles int `json:",omitempty"`
}

// MatchLine is a line of the file by its 1-based number, clipped around a match.
type MatchLine struct {
	Line int
	Text string
}

// Search searches the current revision.
func (m *Memory) Search(ctx context.Context, query string) ([]Match, error) {
	sha, err := m.revision(ctx)
	if err != nil {
		return nil, err
	}
	return m.SearchAt(ctx, sha, query)
}

// SearchAt searches only a request's immutable memory revision.
func (m *Memory) SearchAt(ctx context.Context, revision, query string) ([]Match, error) {
	return m.SearchView(ctx, Pinned(revision), query)
}

// SearchView returns the files in view whose path or text contains any term of
// query: files with more distinct terms first, then in tree order.
func (m *Memory) SearchView(ctx context.Context, view View, query string) ([]Match, error) {
	if err := m.validateRepository(); err != nil {
		return nil, err
	}
	if err := m.validateRevision(ctx, view.revision); err != nil {
		return nil, err
	}
	terms := searchTerms(query)
	if len(terms) == 0 || len(terms) > maxSearchTerms || len(query) > 4096 {
		return nil, ErrSearchQuery
	}
	entries, err := view.entries(ctx, m)
	if err != nil {
		return nil, err
	}
	matches := []Match{}
	err = m.readBlobs(ctx, entries, func(e entry, content string) error {
		if err := validContent(e.path, content); err != nil {
			return err
		}
		if match, ok := matchFile(e.path, content, terms); ok {
			matches = append(matches, match)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(matches, func(a, b Match) int { return cmp.Compare(len(b.Terms), len(a.Terms)) })
	return boundMatches(matches)
}

// boundMatches keeps the first matches that fit one reply and counts the rest.
func boundMatches(matches []Match) ([]Match, error) {
	size := len(`[],"MoreFiles":`) + 20
	for i, match := range matches {
		encoded, err := json.Marshal(match)
		if err != nil {
			return nil, err
		}
		size += len(encoded) + len(",")
		if i > 0 && (i == MaxSearchFiles || size > searchResultBytes) {
			matches[i-1].MoreFiles = len(matches) - i
			return matches[:i], nil
		}
	}
	return matches, nil
}

type searchTerm struct{ text, lower string }

// searchTerms splits query at whitespace. A "phrase" between double quotes
// that end at whitespace is one term; any other quote is literal.
func searchTerms(query string) []searchTerm {
	var terms []searchTerm
	for {
		query = strings.TrimLeftFunc(query, unicode.IsSpace)
		if query == "" {
			return terms
		}
		var text string
		if phrase, rest, ok := cutPhrase(query); ok {
			text, query = phrase, rest
		} else {
			end := strings.IndexFunc(query, unicode.IsSpace)
			if end < 0 {
				end = len(query)
			}
			text, query = query[:end], query[end:]
		}
		term := searchTerm{text, strings.ToLower(text)}
		if !slices.ContainsFunc(terms, func(t searchTerm) bool { return t.lower == term.lower }) {
			terms = append(terms, term)
		}
	}
}

func cutPhrase(query string) (phrase, rest string, ok bool) {
	if query[0] != '"' {
		return "", "", false
	}
	phrase, rest, ok = strings.Cut(query[1:], `"`)
	next, _ := utf8.DecodeRuneInString(rest)
	return phrase, rest, ok && strings.TrimSpace(phrase) != "" && (rest == "" || unicode.IsSpace(next))
}

// excerpt is one candidate for a file's Lines; terms is the set it shows.
type excerpt struct {
	line  int
	text  string
	terms uint64
}

func matchFile(path, content string, terms []searchTerm) (Match, bool) {
	match := Match{Path: path, Lines: []MatchLine{}}
	lowerPath, lower := strings.ToLower(path), strings.ToLower(content)
	for _, term := range terms {
		if strings.Contains(lowerPath, term.lower) || strings.Contains(lower, term.lower) {
			match.Terms = append(match.Terms, term.text)
		}
	}
	if len(match.Terms) == 0 {
		return Match{}, false
	}
	excerpts, lines := excerpts(content, lower, terms)
	match.MoreLines = lines
	var shown uint64
	for len(match.Lines) < MaxSearchLines && len(excerpts) > 0 {
		// Most terms not shown yet, then most terms, then the earliest line.
		best := slices.MaxFunc(excerpts, func(a, b excerpt) int {
			return cmp.Or(
				cmp.Compare(bits.OnesCount64(a.terms&^shown), bits.OnesCount64(b.terms&^shown)),
				cmp.Compare(bits.OnesCount64(a.terms), bits.OnesCount64(b.terms)))
		})
		shown |= best.terms
		match.Lines = append(match.Lines, MatchLine{best.line + 1, strings.Clone(best.text)})
		match.MoreLines--
		excerpts = slices.DeleteFunc(excerpts, func(e excerpt) bool { return e.line == best.line })
	}
	slices.SortFunc(match.Lines, func(a, b MatchLine) int { return cmp.Compare(a.Line, b.Line) })
	return match, true
}

// excerpts returns, in file order, every line where a term starts, and their
// number. A line too long to show whole has one excerpt around each term.
func excerpts(content, lower string, terms []searchTerm) (out []excerpt, lines int) {
	starts := []int{0}
	for i := range len(lower) {
		if lower[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	// Lowering maps rune to rune, so rune offsets, unlike bytes, hold in content.
	type hit struct{ term, at int }
	hits := map[int][]hit{}
	for t, term := range terms {
		for from := 0; ; {
			i := strings.Index(lower[from:], term.lower)
			if i < 0 {
				break
			}
			at := from + i
			line := sort.SearchInts(starts, at+1) - 1
			hits[line] = append(hits[line], hit{t, utf8.RuneCountInString(lower[starts[line]:at])})
			if line+1 == len(starts) {
				break
			}
			from = starts[line+1]
		}
	}
	for number, text := range strings.Split(content, "\n") {
		found := hits[number]
		if len(found) == 0 {
			continue
		}
		lines++
		text = strings.TrimSuffix(text, "\r")
		if utf8.RuneCountInString(text) <= maxLineChars {
			e := excerpt{line: number, text: text}
			for _, h := range found {
				e.terms |= 1 << h.term
			}
			out = append(out, e)
			continue
		}
		runes := []rune(text)
		for _, h := range found {
			e := excerpt{line: number, text: clipAround(runes, h.at, utf8.RuneCountInString(terms[h.term].lower)), terms: 1 << h.term}
			clipped := strings.ToLower(e.text)
			for _, other := range found {
				if strings.Contains(clipped, terms[other.term].lower) {
					e.terms |= 1 << other.term
				}
			}
			out = append(out, e)
		}
	}
	return out, lines
}

// clipAround cuts line to maxLineChars centred on the length characters at at.
func clipAround(line []rune, at, length int) string {
	start := at - max(0, maxLineChars-length)/2
	start = min(max(0, start), len(line)-maxLineChars)
	end := start + maxLineChars
	text := string(line[start:end])
	if start > 0 {
		text = "…" + text
	}
	if end < len(line) {
		text += "…"
	}
	return text
}
