package apiserver

import (
	"context"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
)

func jobCommand(kind string) bool {
	return kind == localapi.CommandJobPause || kind == localapi.CommandJobResume || kind == localapi.CommandJobCancel
}

func (s *server) controlJob(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	if command.ConversationID != "" {
		return localapi.Receipt{}, invalid("%s takes no conversation_id", command.Type)
	}
	var p localapi.JobControlPayload
	if err := decodeStrict(payload, &p); err != nil {
		return localapi.Receipt{}, err
	}
	if p.JobID == "" {
		return localapi.Receipt{}, invalid("job_id is required")
	}
	return receipt(s.Host.ControlJob(ctx, host.JobRequest{RequestID: command.RequestID, Type: command.Type, JobID: p.JobID}))
}

func (s *server) rename(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	var p localapi.RenamePayload
	if err := decodeStrict(payload, &p); err != nil {
		return localapi.Receipt{}, err
	}
	if strings.TrimSpace(p.Name) == "" || len(p.Name) > 200 || !utf8.ValidString(p.Name) {
		return localapi.Receipt{}, invalid("name must be 1..200 bytes of text")
	}
	return receipt(s.Host.RenameConversation(ctx, host.RenameRequest{RequestID: command.RequestID, ConversationID: command.ConversationID, Name: p.Name}))
}

func (s *server) setBackground(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	var p localapi.BackgroundPayload
	if err := decodeStrict(payload, &p); err != nil {
		return localapi.Receipt{}, err
	}
	return receipt(s.Host.SetConversationBackground(ctx, host.BackgroundRequest{RequestID: command.RequestID, ConversationID: command.ConversationID, Background: p.Background}))
}

// occurrences is GET …/jobs/{id}/occurrences: newest first, MaxPageRows at most.
func (s *server) occurrences(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if s.Engine.Tasks == nil {
		return notFound("job")
	}
	jobs, err := s.Engine.Tasks.Jobs(ctx)
	if err != nil {
		return err
	}
	found := false
	for _, job := range jobs {
		found = found || job.ID == id
	}
	if !found {
		return notFound("job")
	}
	occurrences, err := s.Engine.Tasks.Occurrences(ctx, id)
	if err != nil {
		return err
	}
	out := localapi.OccurrenceList{JobID: id, Occurrences: []localapi.Occurrence{}}
	for i := len(occurrences) - 1; i >= 0; i-- {
		if len(out.Occurrences) == limits.MaxPageRows {
			out.Truncated = true
			break
		}
		o := occurrences[i]
		out.Occurrences = append(out.Occurrences, localapi.Occurrence{ID: o.ID, Status: o.Status, ScheduledAt: o.ScheduledAt.UTC(), Error: boundedPtr(o.Error, limits.MaxTextBytes), DeliveryStatus: o.DeliveryStatus})
	}
	return writeJSON(w, http.StatusOK, out)
}
