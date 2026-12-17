package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/memory"
)

// Read-only file history of committed memory. Only this profile's memory
// repository is read; revisions and commits outside main's current history,
// paths outside the memory tree and anything but regular Markdown files are
// all "not found", so a caller learns nothing about other objects.

const maxHistoryOffset = 1 << 20

func (s *server) memoryHistory(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	revision, path, cursor := q.Get("revision"), q.Get("path"), q.Get("cursor")
	if !validRevision(revision) {
		return invalid("revision must be a full commit id")
	}
	limit, err := intParam(r, "limit", 50, 1, memory.MaxHistoryVersions)
	if err != nil {
		return err
	}
	offset := 0
	if cursor != "" {
		if offset, err = strconv.Atoi(cursor); err != nil || offset < 1 || offset > maxHistoryOffset || strconv.Itoa(offset) != cursor {
			return invalid("invalid cursor")
		}
	}
	if path == "" {
		return notFound("memory file")
	}
	if revision, err = s.memoryRevision(ctx, revision); err != nil {
		return err
	}
	history, err := s.Engine.Memory.HistoryAt(ctx, revision, path, offset, limit)
	if err != nil {
		return historyError(ctx, err)
	}
	out := localapi.MemoryHistory{Revision: history.Revision, Path: history.Path, Versions: []localapi.MemoryVersion{}}
	if history.Next > 0 {
		out.NextCursor = strconv.Itoa(history.Next)
	}
	for _, v := range history.Versions {
		out.Versions = append(out.Versions, localapi.MemoryVersion{Commit: v.Commit, Parent: v.Parent, Time: v.Time, Author: v.Author, Message: v.Message, Change: v.Change})
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) memoryVersion(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	q := r.URL.Query()
	revision, commit, path := q.Get("revision"), q.Get("commit"), q.Get("path")
	if !validRevision(revision) || commit == "" || !validRevision(commit) {
		return invalid("revision and commit must be full commit ids")
	}
	if path == "" {
		return notFound("memory file")
	}
	revision, err := s.memoryRevision(ctx, revision)
	if err != nil {
		return err
	}
	pair, err := s.Engine.Memory.VersionAt(ctx, revision, commit, path)
	if err != nil {
		return historyError(ctx, err)
	}
	side := func(v memory.VersionSide) localapi.MemoryVersionSide {
		out := localapi.MemoryVersionSide{Commit: v.Commit}
		if v.Content != nil {
			b := bounded(*v.Content, len(*v.Content), limits.MaxMemoryBytes)
			out.Content = &b
		}
		return out
	}
	out := localapi.MemoryVersionPair{Revision: pair.Revision, Path: pair.Path, Current: side(pair.Current)}
	if pair.Previous != nil {
		previous := side(*pair.Previous)
		out.Previous = &previous
	}
	return writeJSON(w, http.StatusOK, out)
}

// historyError hides why a history read failed: unreachable, missing and
// invalid revisions, commits and paths look the same.
func historyError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return err
	}
	if errors.Is(err, memory.ErrHistoryScope) {
		return notFound("memory revision")
	}
	return notFound("memory file")
}
