package apiserver

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// content pages one full field of a history row that the transcript bounded.
func (s *server) content(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	mid, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil || mid <= 0 {
		return invalid("message id must be a positive integer")
	}
	field := r.URL.Query().Get("field")
	switch field {
	case localapi.ContentText, localapi.ContentCode, localapi.ContentStdout, localapi.ContentStderr, localapi.ContentValue, localapi.ContentError:
	default:
		return invalid("field must be text, code, stdout, stderr, value or error")
	}
	offset, err := intParam(r, "offset", 0, 0, math.MaxInt32)
	if err != nil {
		return err
	}
	limit, err := intParam(r, "limit", localapi.MaxContentPageBytes, 1, localapi.MaxContentPageBytes)
	if err != nil {
		return err
	}
	if _, err = s.conversationView(ctx, id); err != nil {
		return err
	}
	m, err := s.Engine.Store.MessageViewFull(ctx, id, mid)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("message")
	}
	if err != nil {
		return err
	}
	value := contentField(m, field)
	if store.IsArchive(id) {
		value = store.ArchiveBody(value)
	}
	if offset > len(value) {
		return invalid("offset exceeds the field size of %d bytes", len(value))
	}
	if offset < len(value) && !utf8.RuneStart(value[offset]) {
		return invalid("offset must be at a UTF-8 character boundary")
	}
	end := min(offset+limit, len(value))
	for end > offset && end < len(value) && !utf8.RuneStart(value[end]) {
		end--
	}
	if end == offset && offset < len(value) {
		// limit is smaller than one character: return that character whole.
		end = offset + 1
		for end < len(value) && !utf8.RuneStart(value[end]) {
			end++
		}
	}
	page := localapi.ContentPage{Field: field, Offset: offset, Text: value[offset:end], Bytes: len(value)}
	if end < len(value) {
		page.NextOffset = &end
	}
	return writeJSON(w, http.StatusOK, page)
}

// contentField selects the full value behind the bounded row fields of rows()
// and fillResult: an unstructured tool result is shown as the step error.
func contentField(m store.MessageView, field string) string {
	switch field {
	case localapi.ContentCode:
		return m.Code.Text
	case localapi.ContentStdout:
		return m.Stdout.Text
	case localapi.ContentStderr:
		return m.Stderr.Text
	case localapi.ContentValue:
		return m.Value.Text
	case localapi.ContentError:
		structured := m.Stdout.Bytes+m.Stderr.Bytes+m.Value.Bytes+m.Error.Bytes > 0 || strings.HasPrefix(strings.TrimSpace(m.Text.Text), "{")
		if m.Role == "tool" && !structured {
			return m.Text.Text
		}
		return m.Error.Text
	}
	return m.Text.Text
}
