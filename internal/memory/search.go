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
	maxWindows     = 10000 // of the long lines of one file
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
	parsed, err := ParseQuery(query)
	if err != nil {
		return nil, err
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
		if match, ok := parsed.Match(e.path, content); ok {
			matches = append(matches, match)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return Rank(matches)
}

// Query is a parsed search query.
type Query struct{ terms []searchTerm }

// ParseQuery reads a query of 1 to 64 words or quoted phrases, else ErrSearchQuery.
func ParseQuery(query string) (Query, error) {
	if len(query) > 4096 {
		return Query{}, ErrSearchQuery
	}
	terms := searchTerms(query)
	if len(terms) == 0 || len(terms) > maxSearchTerms {
		return Query{}, ErrSearchQuery
	}
	return Query{terms}, nil
}

// Rank orders matches, the most distinct terms first and otherwise as given,
// and keeps the first ones that fit one reply.
func Rank(matches []Match) ([]Match, error) {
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
		if i == 0 && size > searchResultBytes {
			return nil, errors.New("memory search path exceeds the result size")
		}
		if i == MaxSearchFiles || size > searchResultBytes {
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
	line, start int
	text        string
	terms       uint64
}

// Match reports whether path or content has any term of the query, and where.
func (q Query) Match(path, content string) (Match, bool) {
	terms := q.terms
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
	candidates, lines := excerpts(content, lower, terms)
	var picked []excerpt
	var shown uint64
	pickedLines := map[int]int{}
	for len(picked) < MaxSearchLines && len(candidates) > 0 {
		// Most terms not shown yet, then a new line, then most terms, then the
		// earliest line. Up to MaxSearchLines terms are therefore all shown.
		best := slices.MaxFunc(candidates, func(a, b excerpt) int {
			return cmp.Or(
				cmp.Compare(bits.OnesCount64(a.terms&^shown), bits.OnesCount64(b.terms&^shown)),
				cmp.Compare(pickedLines[b.line], pickedLines[a.line]),
				cmp.Compare(bits.OnesCount64(a.terms), bits.OnesCount64(b.terms)))
		})
		picked = append(picked, best)
		shown |= best.terms
		pickedLines[best.line] = 1
		// A long line comes again only for a term that nothing shows yet.
		candidates = slices.DeleteFunc(candidates, func(e excerpt) bool { return pickedLines[e.line] > 0 && e.terms&^shown == 0 })
	}
	match.MoreLines = lines - len(pickedLines)
	slices.SortFunc(picked, func(a, b excerpt) int {
		return cmp.Or(cmp.Compare(a.line, b.line), cmp.Compare(a.start, b.start))
	})
	for _, e := range picked {
		match.Lines = append(match.Lines, MatchLine{e.line + 1, strings.Clone(e.text)})
	}
	return match, true
}

// hit is a term's occurrence in a line, in characters.
type hit struct{ term, at, end int }

// excerpts returns, in file order, every line where a term starts, and their
// number. A line too long to show whole has one excerpt for each set of terms
// that fits together.
func excerpts(content, lower string, terms []searchTerm) (out []excerpt, lines int) {
	starts := []int{0}
	for i := range len(lower) {
		if lower[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	hits := map[int][]hit{}
	for t, term := range terms {
		length := utf8.RuneCountInString(term.lower)
		line, from, at := -1, 0, 0
		for {
			i := strings.Index(lower[from:], term.lower)
			if i < 0 {
				break
			}
			// Lowering maps rune to rune, so rune offsets, unlike bytes, hold in content.
			if found := sort.SearchInts(starts, from+i+1) - 1; found != line {
				line = found
				at = utf8.RuneCountInString(lower[starts[line] : from+i])
			} else {
				at += utf8.RuneCountInString(lower[from : from+i])
			}
			hits[line] = append(hits[line], hit{t, at, at + length})
			from += i + len(term.lower)
			at += length
			// A phrase over several lines may start again in each of them.
			if line+1 < len(starts) {
				from = min(from, starts[line+1])
			}
		}
	}
	windows := 0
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
		slices.SortFunc(found, func(a, b hit) int { return cmp.Compare(a.at, b.at) })
		runes, seen := []rune(text), map[uint64]bool{}
		for i := range found {
			if windows++; windows > maxWindows {
				break // a file made of hits: enough to choose from
			}
			start, set := window(found, i, len(runes))
			if !seen[set] {
				seen[set] = true
				out = append(out, excerpt{number, start, clip(runes, start), set})
			}
		}
	}
	return out, lines
}

// window places maxLineChars of a longer line around hits[first] and the later
// hits that fit with it. It returns the start and the set of terms inside.
func window(hits []hit, first, length int) (start int, terms uint64) {
	at, end := hits[first].at, hits[first].end
	for _, h := range hits[first:] {
		if h.at >= at+maxLineChars {
			break
		}
		if h.end <= at+maxLineChars {
			end = max(end, h.end)
		}
	}
	start = at - max(0, maxLineChars-(end-at))/2
	start = min(max(0, start), length-maxLineChars)
	terms = 1 << hits[first].term // even when longer than the window
	for i := first; i >= 0 && hits[i].at >= start; i-- {
		if hits[i].end <= start+maxLineChars {
			terms |= 1 << hits[i].term
		}
	}
	for _, h := range hits[first:] {
		if h.at >= start+maxLineChars {
			break
		}
		if h.end <= start+maxLineChars {
			terms |= 1 << h.term
		}
	}
	return start, terms
}

func clip(line []rune, start int) string {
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
