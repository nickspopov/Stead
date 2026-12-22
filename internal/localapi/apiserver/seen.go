package apiserver

import (
	"context"
	"net/http"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// withAttention sets what the owner has not seen of listed roots; like
// withReminders, an error fails the read.
func (s *server) withAttention(ctx context.Context, conversation string, list ...*localapi.Conversation) error {
	unseen, err := s.Host.Attention(ctx, conversation)
	if err != nil {
		return err
	}
	for _, c := range list {
		if c.Origin == localapi.OriginChild || c.Origin == localapi.OriginArchive {
			continue
		}
		a := projectAttention(unseen[c.ID])
		c.Attention = &a
	}
	return nil
}

func projectAttention(u host.Attention) localapi.Attention {
	a := localapi.Attention{FailedRun: u.FailedRun, FailedJob: u.FailedJob}
	if u.MessageID != 0 || u.ActionSeq != 0 {
		a.Reply = &localapi.ReplyMark{MessageID: u.MessageID, ActionSeq: u.ActionSeq}
	}
	if a != (localapi.Attention{}) {
		a.ReadFrom = u.ReadFrom
	}
	return a
}

// seen is POST …/conversations/{id}/seen (localapi.SeenReport).
func (s *server) seen(w http.ResponseWriter, r *http.Request) error {
	var report localapi.SeenReport
	if err := decodeStrict(r.Body, &report); err != nil {
		return err
	}
	if report.MessageID < 0 || report.ActionSeq < 0 || report.FailedJob < 0 {
		return invalid("positions must not be negative")
	}
	ctx, id := r.Context(), r.PathValue("id")
	err := s.Host.MarkSeen(ctx, id, store.Seen{MessageID: report.MessageID, ActionSeq: report.ActionSeq, RunID: report.RunID, FailedJob: report.FailedJob})
	if err != nil {
		return hostError(err)
	}
	left, err := s.Host.Attention(ctx, id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.SeenReply{Attention: projectAttention(left[id]), LastRun: left[id].LastRun})
}
