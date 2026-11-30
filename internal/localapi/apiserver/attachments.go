package apiserver

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// maxAttachmentBody is the body bound of the attachment upload route only;
// every other route keeps limits.MaxBodyBytes.
const maxAttachmentBody = localapi.MaxAttachmentBytes

// stageAttachment is POST /conversations/{id}/attachments: the body is the raw
// file (pasted bytes), Content-Type its MIME and X-Attachment-Name its display name.
func (s *server) stageAttachment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return invalid("attachment body is empty")
	}
	name := r.Header.Get(localapi.AttachmentNameHeader)
	if q := r.URL.Query().Get("name"); q != "" {
		// A header cannot carry a UTF-8 name; the query can.
		name = q
	}
	staged, err := s.Host.StageAttachment(ctx, id, name, r.Header.Get("Content-Type"), data)
	if err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusCreated, stagedReply(staged))
}

// stageAttachmentPath is POST /conversations/{id}/attachments/path: the daemon
// copies the local file named by the JSON body, so a file of any size never
// crosses the HTTP body.
func (s *server) stageAttachmentPath(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	var body localapi.StagePathRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !filepath.IsAbs(body.Path) {
		return invalid("body must be {\"path\": absolute path}")
	}
	staged, err := s.Host.StageFile(ctx, id, body.Path)
	if err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusCreated, stagedReply(staged))
}

func stagedReply(a host.StagedAttachment) localapi.StagedAttachment {
	return localapi.StagedAttachment{ID: a.ID, Name: a.Name, MIME: a.MIME, Bytes: a.Bytes, Path: a.Path, Inline: a.Inline}
}

// stagedAttachment is GET /conversations/{id}/attachments/{aid}: the bytes of
// one staged file, for the composer card, thumbnail and lightbox. Range
// requests answer 206.
func (s *server) stagedAttachment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	staged, f, err := s.Host.OpenStaged(ctx, id, r.PathValue("aid"))
	if err != nil {
		return hostError(err)
	}
	defer f.Close()
	serveFile(w, r, f, servedType(staged.MIME))
	return nil
}

// messageFile serves attachment index of message mid when it is a file the
// row recorded, opened beneath the artifact directory; Range answers 206.
func (s *server) messageFile(w http.ResponseWriter, r *http.Request, conv string, mid int64, index int) error {
	file, err := s.Engine.Store.MessageFile(r.Context(), conv, mid, index)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("attachment")
	}
	if err != nil {
		return err
	}
	f, err := s.Host.OpenArtifactFile(file.Path)
	if err != nil {
		return hostError(err)
	}
	defer f.Close()
	serveFile(w, r, f, servedType(file.MIME))
	return nil
}

// deleteStaged is DELETE /conversations/{id}/attachments/{aid}: the owner
// removed an unsent file from the tray; its copy and record are deleted.
func (s *server) deleteStaged(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := s.conversationView(r.Context(), id); err != nil {
		return err
	}
	if err := s.Host.DeleteStaged(r.Context(), id, r.PathValue("aid")); err != nil {
		return hostError(err)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// stagedPath is GET /conversations/{id}/attachments/{aid}/path and
// messageFilePath GET /conversations/{id}/messages/{mid}/attachments/{index}/path:
// the resolved artifact path of one attachment of the conversation, for the
// desktop's Open and Reveal in Finder.
func (s *server) stagedPath(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	if _, err := s.conversationView(r.Context(), id); err != nil {
		return err
	}
	path, err := s.Host.StagedPath(r.Context(), id, r.PathValue("aid"))
	if err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusOK, localapi.AttachmentPath{Path: path})
}

func (s *server) messageFilePath(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	mid, err := strconv.ParseInt(r.PathValue("mid"), 10, 64)
	if err != nil || mid <= 0 {
		return invalid("message id must be a positive integer")
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 {
		return invalid("attachment index must be a non-negative integer")
	}
	if _, err = s.conversationView(r.Context(), id); err != nil {
		return err
	}
	file, err := s.Engine.Store.MessageFile(r.Context(), id, mid, index)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("attachment")
	}
	if err != nil {
		return err
	}
	path, err := s.Host.ResolveArtifact(file.Path)
	if err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusOK, localapi.AttachmentPath{Path: path})
}

func serveFile(w http.ResponseWriter, r *http.Request, f *os.File, contentType string) {
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, f)
}

// servedType is localapi.SafeMediaType, octet-stream for anything else.
func servedType(mime string) string {
	if safe, ok := localapi.SafeMediaType(mime); ok {
		return safe
	}
	return "application/octet-stream"
}
