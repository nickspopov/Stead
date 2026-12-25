package apiserver

import (
	"encoding/json"
	"fmt"
	"github.com/nickspopov/stead/internal/localapi"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/engine"
)

const (
	// subscriberEvents bounds one client's queue; overflow ends the stream with resync.
	subscriberEvents = 256
	// writeTimeout drops a client whose socket stops draining.
	writeTimeout = 10 * time.Second
	keepalive    = 15 * time.Second
)

func (s *server) events(w http.ResponseWriter, r *http.Request) error {
	conversation := r.URL.Query().Get("conversation_id")
	if conversation != "" {
		if _, err := s.conversationView(r.Context(), conversation); err != nil {
			return err
		}
	}
	controller := http.NewResponseController(w)
	start := func() {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
	}
	var after uint64
	if cursor := r.URL.Query().Get("after"); cursor != "" {
		instance, seq, ok := strings.Cut(cursor, ":")
		n, err := strconv.ParseUint(seq, 10, 64)
		if !ok || err != nil || instance == "" {
			return invalid("after must be a cursor <instance>:<seq>")
		}
		if instance != s.Instance {
			start()
			return s.resync(w, controller, "restart")
		}
		after = n
	}
	sub, ok := s.Hub.Subscribe(after, subscriberEvents)
	start()
	if !ok {
		return s.resync(w, controller, "gap")
	}
	defer sub.Close()
	if err := s.flush(w, controller, ": connected\n\n"); err != nil {
		return nil
	}
	ticker := time.NewTicker(keepalive)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return nil
		case <-ticker.C:
			if s.flush(w, controller, ": keepalive\n\n") != nil {
				return nil
			}
		case event, open := <-sub.Events():
			if !open {
				if sub.Overflowed() {
					return s.resync(w, controller, "slow_reader")
				}
				return nil
			}
			if conversation != "" && event.ConversationID != conversation && event.ConversationID != "" {
				continue
			}
			frame, err := s.frame(event)
			if err != nil {
				return err
			}
			if s.flush(w, controller, frame) != nil {
				return nil
			}
		}
	}
}

func (s *server) resync(w http.ResponseWriter, controller *http.ResponseController, reason string) error {
	payload, _ := json.Marshal(localapi.ResyncPayload{Reason: reason})
	data, _ := json.Marshal(localapi.Event{Kind: localapi.EventResync, Payload: payload})
	s.flush(w, controller, "data: "+string(data)+"\n\n")
	return nil
}

// flush writes one frame with a deadline so a stalled reader is dropped
// instead of holding this goroutine; the runtime never waits on it.
func (s *server) flush(w http.ResponseWriter, controller *http.ResponseController, frame string) error {
	controller.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := fmt.Fprint(w, frame); err != nil {
		return err
	}
	return controller.Flush()
}

func (s *server) frame(event engine.Event) (string, error) {
	return eventFrame(event, s.ProfileID, s.Instance+":"+strconv.FormatUint(event.Seq, 10))
}

// eventFrame renders one SSE frame of a profile's engine event; cursor is also the SSE id.
func eventFrame(event engine.Event, profile, cursor string) (string, error) {
	var payload any
	switch event.Kind {
	case engine.EventRunStarted, engine.EventRunFinished:
		payload = localapi.RunPayload{RunID: event.RunID, Status: event.Status, Notice: event.Notice, Background: event.Background, Failure: event.Failure, FailedModel: event.FailedModel}
	case engine.EventMessageAppended:
		payload = localapi.MessagePayload{ID: event.MessageID, Role: event.Role, ToolCallID: event.ToolCallID}
	case engine.EventToolStarted, engine.EventToolFinished:
		p := localapi.ToolPayload{RunID: event.RunID, CallID: event.ToolCallID, ToolName: event.ToolName, Status: event.Status}
		if event.DurationNS > 0 {
			ms := event.DurationNS / int64(time.Millisecond)
			p.DurationMS = &ms
		}
		payload = p
	case engine.EventChildChanged:
		payload = localapi.ChildPayload{ChildID: event.ChildID, ParentID: event.ConversationID, Status: event.Status}
	case engine.EventShellChanged:
		payload = localapi.ShellPayload{ShellID: event.ShellID, Status: event.Status, Running: event.Status == "running"}
	case engine.EventMemoryCommitted:
		payload = localapi.MemoryPayload{}
	case localapi.EventJobOccurred:
		payload = localapi.JobPayload{JobID: event.JobID, OccurrenceID: event.OccurrenceID, Status: event.Status, Background: event.Background}
	case engine.EventReminderDue:
		payload = localapi.ReminderDuePayload{ReminderID: event.ReminderID}
	case engine.EventResidentReply:
		r := event.Reply
		payload = localapi.ResidentReplyPayload{RunID: event.RunID, Kind: r.Kind, Audience: r.Audience, MessageID: r.MessageID, ActionSeq: r.ActionSeq, ActionID: r.ActionID, TargetMessageID: r.TargetMessageID}
	case engine.EventResidentChanged:
		payload = localapi.ResidentChangedPayload{Mode: event.Lifecycle.Mode, Epoch: event.Lifecycle.Epoch}
	case engine.EventBoardChanged, engine.EventBoardState:
		payload = localapi.BoardPayload{Scope: event.Status}
	case localapi.EventSnapshotInvalidate:
		payload = localapi.InvalidatePayload{Reason: event.Status, Sections: event.Sections}
	default:
		payload = struct{}{}
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	var at *time.Time
	if !event.At.IsZero() {
		t := event.At.UTC()
		at = &t
	}
	data, err := json.Marshal(localapi.Event{Seq: int64(event.Seq), Cursor: cursor, ProfileID: profile, ConversationID: event.ConversationID, Kind: event.Kind, At: at, Payload: raw})
	if err != nil {
		return "", err
	}
	if len(data) > limits.MaxEventBytes {
		data, _ = json.Marshal(localapi.Event{Seq: int64(event.Seq), Cursor: cursor, ProfileID: profile, ConversationID: event.ConversationID, Kind: localapi.EventSnapshotInvalidate, Payload: json.RawMessage(`{"reason":"oversized_event"}`)})
	}
	return "id: " + cursor + "\ndata: " + string(data) + "\n\n", nil
}
