package apiserver

import (
	"context"
	"io"
	"net/http"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func projectReminder(r store.Reminder) localapi.Reminder {
	return localapi.Reminder{ID: r.ID, Text: r.Text, DueAt: time.Unix(0, r.DueNS).UTC(), ShownAt: time.Unix(0, r.ShownNS).UTC(), Revision: r.Revision}
}

func (s *server) answerReminder(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	req := host.ReminderRequest{RequestID: command.RequestID, Type: command.Type, ConversationID: command.ConversationID}
	if command.Type == localapi.CommandReminderSnooze {
		var p localapi.ReminderSnoozePayload
		if err := decodeStrict(payload, &p); err != nil {
			return localapi.Receipt{}, err
		}
		req.ReminderID, req.Revision, req.Until = p.ReminderID, p.Revision, p.Until
	} else {
		var p localapi.ReminderDonePayload
		if err := decodeStrict(payload, &p); err != nil {
			return localapi.Receipt{}, err
		}
		req.ReminderID, req.Revision = p.ReminderID, p.Revision
	}
	if req.ReminderID == "" || req.Revision < 1 {
		return localapi.Receipt{}, invalid("reminder_id and revision are required")
	}
	return receipt(s.Host.AnswerReminder(ctx, req))
}

func (s *server) kickOffReminder(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	var p localapi.ReminderKickOffPayload
	if err := decodeStrict(payload, &p); err != nil {
		return localapi.Receipt{}, err
	}
	if p.ReminderID == "" || p.Revision < 1 {
		return localapi.Receipt{}, invalid("reminder_id and revision are required")
	}
	return receipt(s.Host.KickOffReminder(ctx, host.KickOffRequest{RequestID: command.RequestID, ConversationID: command.ConversationID, ReminderID: p.ReminderID, Revision: p.Revision, Mode: p.Mode, ResidentEpoch: p.ResidentEpoch}))
}

// withReminders sets the due reminders of listed conversations; an error fails
// the read, so a client keeps what it has instead of losing reminders.
func (s *server) withReminders(ctx context.Context, conversation string, list ...*localapi.Conversation) error {
	shown, err := s.Engine.Store.ShownReminders(ctx, conversation)
	if err != nil {
		return err
	}
	due := map[string][]localapi.Reminder{}
	for _, r := range shown {
		due[r.ConversationID] = append(due[r.ConversationID], projectReminder(r))
	}
	for _, c := range list {
		c.Reminders = due[c.ID]
	}
	return nil
}

// reminders is GET …/reminders.
func (s *server) reminders(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	shown, err := s.Engine.Store.ShownReminders(ctx, "")
	if err != nil {
		return err
	}
	list := localapi.ReminderList{Reminders: []localapi.ShownReminder{}}
	if len(shown) == 0 {
		return writeJSON(w, http.StatusOK, list)
	}
	catalog, err := s.catalog(ctx)
	if err != nil {
		return err
	}
	titles := map[string]string{}
	for _, item := range shown {
		id := item.ConversationID
		if _, ok := titles[id]; !ok {
			view, err := s.conversationView(ctx, id)
			if err != nil {
				return err
			}
			origin, err := s.origin(ctx, id)
			if err != nil {
				return err
			}
			c := s.project(ctx, view, origin, catalog)
			titles[id] = c.Title
			if c.Resident != nil {
				titles[id] = "Resident"
			}
		}
		list.Reminders = append(list.Reminders, localapi.ShownReminder{Reminder: projectReminder(item), ConversationID: id, Title: titles[id]})
	}
	return writeJSON(w, http.StatusOK, list)
}
