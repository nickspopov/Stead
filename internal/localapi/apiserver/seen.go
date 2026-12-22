package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"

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
	err := s.Host.MarkSeen(r.Context(), r.PathValue("id"), store.Seen{MessageID: report.MessageID, ActionSeq: report.ActionSeq, RunID: report.RunID, FailedJob: report.FailedJob})
	if err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

// itemSeen is GET …/conversations/{id}/seen (localapi.SeenItem).
func (s *server) itemSeen(w http.ResponseWriter, r *http.Request) error {
	item := store.Seen{RunID: r.URL.Query().Get("run")}
	for name, part := range map[string]*int64{"message_id": &item.MessageID, "action_seq": &item.ActionSeq} {
		raw := r.URL.Query().Get(name)
		if raw == "" {
			continue
		}
		var err error
		if *part, err = strconv.ParseInt(raw, 10, 64); err != nil || *part < 0 {
			return invalid("%s must be a non-negative integer", name)
		}
	}
	seen, err := s.Engine.Store.RunSeen(r.Context(), r.PathValue("id"), item)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("conversation")
	}
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.SeenItem{Seen: seen})
}
