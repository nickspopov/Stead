package apiserver

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/store"
)

const (
	maxSearchQueryBytes = 1024
	snippetBytes        = 320
)

func searchQuery(r *http.Request) (string, error) {
	q := r.URL.Query().Get("q")
	if strings.TrimSpace(q) == "" || len(q) > maxSearchQueryBytes || !utf8.ValidString(q) {
		return "", invalid("q must be 1..%d bytes of text", maxSearchQueryBytes)
	}
	return q, nil
}

// search is GET …/search?q=&limit=: store.Search (literal, ASCII
// case-insensitive LIKE over message text, newest first).
func (s *server) search(w http.ResponseWriter, r *http.Request) error {
	q, err := searchQuery(r)
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit", 20, 1, limits.MaxPageRows)
	if err != nil {
		return err
	}
	hits, err := s.Engine.Store.Search(r.Context(), q, limit)
	if err != nil {
		return err
	}
	out := localapi.SearchResults{Query: q, Hits: []localapi.SearchHit{}}
	for _, hit := range hits {
		out.Hits = append(out.Hits, localapi.SearchHit{ConversationID: hit.ConversationID, MessageID: hit.Message.ID, Role: hit.Message.Role, Snippet: snippet(hit.Message.Text, q)})
	}
	return writeJSON(w, http.StatusOK, out)
}

// memorySearch is GET …/memory/search?q=&revision=: committed memory at one
// revision, as the memory.search capability.
func (s *server) memorySearch(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q, err := searchQuery(r)
	if err != nil {
		return err
	}
	revision := r.URL.Query().Get("revision")
	if !validRevision(revision) {
		return invalid("revision must be a full commit id")
	}
	revision, err = s.memoryRevision(ctx, revision)
	if err != nil {
		return err
	}
	matches, err := s.Engine.Memory.SearchAt(ctx, revision, q)
	if err != nil {
		if errors.Is(err, memory.ErrSearchQuery) {
			return invalid("%v", err)
		}
		return notFound("memory revision")
	}
	out := localapi.MemorySearchResults{Revision: revision, Query: q, Matches: []localapi.MemoryMatch{}}
	for _, m := range matches {
		match := localapi.MemoryMatch{Path: m.Path}
		if len(m.Lines) > 0 {
			match.Snippet = localapi.BoundedText{Text: m.Lines[0].Text, Bytes: len(m.Lines[0].Text)}
		}
		out.Matches = append(out.Matches, match)
	}
	return writeJSON(w, http.StatusOK, out)
}

// snippet is store.Snippet as bounded text: the head when q is not found
// byte-wise.
func snippet(text, q string) localapi.BoundedText {
	clipped := store.Snippet(text, q, snippetBytes)
	return localapi.BoundedText{Text: clipped, Bytes: len(text), Truncated: len(clipped) < len(text)}
}
