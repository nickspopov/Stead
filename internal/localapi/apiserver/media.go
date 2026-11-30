package apiserver

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// attachment serves the bytes of one stored image after re-validating them
// with the same bounds as ingress, so a row written by an older or broken
// path is never handed to a renderer.
func (s *server) attachment(w http.ResponseWriter, r *http.Request) error {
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
	mime, data, err := s.Engine.Store.MessageImage(r.Context(), id, mid, index)
	if errors.Is(err, store.ErrNotFound) {
		return s.messageFile(w, r, id, mid, index)
	}
	if err != nil {
		return err
	}
	if len(data) > base64.StdEncoding.EncodedLen(hostfiles.MaxImageBytes) {
		return invalidMedia("image exceeds the 5 MiB limit")
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil {
		return invalidMedia("stored image is not valid base64")
	}
	image, err := hostfiles.ValidateImage(decoded, mime)
	if err != nil {
		return invalidMedia(err.Error())
	}
	w.Header().Set("Content-Type", image.MIME)
	w.Header().Set("Content-Length", strconv.Itoa(len(decoded)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, err = w.Write(decoded)
	return err
}

// artifact serves one published artifact; http.ServeContent answers Range
// requests with 206 and Content-Range.
func (s *server) artifact(w http.ResponseWriter, r *http.Request) error {
	id, err := strconv.ParseInt(r.PathValue("aid"), 10, 64)
	if err != nil || id <= 0 {
		return invalid("artifact id must be a positive integer")
	}
	a, file, err := s.Engine.Store.OpenArtifact(r.Context(), id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return notFound("artifact")
	case errors.Is(err, store.ErrArtifactGone):
		return apiError(http.StatusGone, localapi.CodeGone, "artifact unavailable")
	case err != nil:
		return err
	}
	defer file.Close()
	w.Header().Set("Content-Type", a.MIME)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, "", time.Time{}, file)
	return nil
}

// linkArtifacts fills Step.Artifacts for the steps among rows.
func (s *server) linkArtifacts(ctx context.Context, conv string, rows []localapi.Row) error {
	steps := map[string]*localapi.Step{}
	var calls []string
	for _, row := range rows {
		if row.Step != nil {
			steps[row.Step.CallID] = row.Step
			calls = append(calls, row.Step.CallID)
		}
	}
	found, err := s.Engine.Store.ArtifactsForCalls(ctx, conv, calls)
	if err != nil {
		return err
	}
	for call, items := range found {
		for _, a := range items {
			steps[call].Artifacts = append(steps[call].Artifacts, localapi.Artifact{ID: a.ID, Name: a.Name, MIME: a.MIME, Bytes: a.Bytes, Caption: a.Caption, CreatedAt: time.Unix(0, a.CreatedNS).UTC(), Evicted: a.Evicted})
		}
	}
	return nil
}

func invalidMedia(message string) *HTTPError {
	return apiError(http.StatusUnprocessableEntity, localapi.CodeInvalidMedia, message)
}
