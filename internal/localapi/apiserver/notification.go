package apiserver

import (
	"errors"
	"net/http"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// notificationPreview serves localapi.NotificationPreview.
func (s *server) notificationPreview(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, runID := r.PathValue("id"), r.PathValue("run")
	view, err := s.conversationView(ctx, id)
	if err != nil {
		return err
	}
	origin, err := s.origin(ctx, id)
	if err != nil {
		return err
	}
	if origin == localapi.OriginChild || origin == localapi.OriginArchive {
		return notFound("notification preview")
	}
	runs, err := s.Engine.Store.RunSummaries(ctx, id, []string{runID})
	if err != nil {
		return err
	}
	if len(runs) != 1 {
		return notFound("run")
	}
	run := runs[0]
	_, err = s.Engine.Store.Resident(ctx, id)
	resident := err == nil
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	preview := localapi.NotificationPreview{ConversationID: id, RunID: run.ID, Status: run.Status, Origin: origin, Resident: resident, Background: view.Background}
	if view.Background {
		return writeJSON(w, http.StatusOK, preview)
	}
	switch {
	case run.Status == "failed" && resident:
		preview.Title = "Resident"
		return writeJSON(w, http.StatusOK, preview)
	case run.Status == "completed" && !resident:
		finals, err := s.Engine.Store.MessageViews(ctx, id, []int64{run.FinalMessageID}, limits.MaxTextBytes)
		if err != nil {
			return err
		}
		if len(finals) != 1 || finals[0].Role != "assistant" || finals[0].ToolCallID != "" || finals[0].RunID != run.ID {
			return notFound("run final")
		}
		preview.Text = clipped(finals[0].Text, limits.MaxTextBytes)
	case run.Status != "failed":
		return notFound("notification preview")
	}
	catalog, err := s.catalog(ctx)
	if err != nil {
		return err
	}
	preview.Title = s.project(ctx, view, origin, catalog).Title
	return writeJSON(w, http.StatusOK, preview)
}
