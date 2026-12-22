package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestReminderListEventAndAnswers(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "remind-1", "")
	now := time.Now()
	for _, text := range []string{"first", "second"} {
		if _, _, err := d.host.Store.CreateReminder(ctx, conv, text, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := d.host.Store.CreateReminder(ctx, conv, "tomorrow", now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	events := rawEvents(t, d.socket, "")
	time.Sleep(100 * time.Millisecond) // let the handler subscribe
	if err := d.host.ShowDueReminders(ctx, now); err != nil {
		t.Fatal(err)
	}
	for {
		event := nextEvent(t, events)
		if event.Kind != localapi.EventReminderDue {
			continue
		}
		var p localapi.ReminderDuePayload
		if json.Unmarshal(event.Payload, &p) != nil || p.ReminderID == "" || event.ConversationID != conv || strings.Contains(string(event.Payload), "first") {
			t.Fatalf("%+v %s", event, event.Payload)
		}
		break
	}
	due, err := d.client.Reminders(ctx)
	if err != nil || len(due.Reminders) != 2 || due.Reminders[0].ConversationID != conv || due.Reminders[0].Title == "" {
		t.Fatalf("%+v %v", due, err)
	}
	listed := func() []localapi.Reminder {
		t.Helper()
		// Reading the conversation is not an answer.
		snapshot, err := d.client.Snapshot(ctx, conv, 10)
		if err != nil {
			t.Fatal(err)
		}
		list, err := d.client.Conversations(ctx, "", 0, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range list.Conversations {
			if c.ID == conv {
				if len(c.Reminders) != len(snapshot.Conversation.Reminders) {
					t.Fatalf("list %+v snapshot %+v", c.Reminders, snapshot.Conversation.Reminders)
				}
				return c.Reminders
			}
		}
		t.Fatal("conversation missing")
		return nil
	}
	shown := listed()
	if shown = listed(); len(shown) != 2 {
		t.Fatalf("shown %+v", shown)
	}
	if receipt, err := d.client.ReminderDone(ctx, "done-1", conv, shown[0].ID, shown[0].Revision); err != nil || receipt.Status != localapi.ReceiptSettled {
		t.Fatal(receipt, err)
	}
	if _, err = d.client.ReminderSnooze(ctx, "snooze-0", conv, shown[0].ID, shown[0].Revision, now.Add(time.Hour)); apiCode(err) != localapi.CodeConflict {
		t.Fatal(err)
	}
	if left := listed(); len(left) != 1 || left[0].ID != shown[1].ID {
		t.Fatalf("left %+v", left)
	}

	// The web gateway has the same state and actions.
	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1", State: func() string { return "running" }})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(localapi.Command{RequestID: "snooze-1", Type: localapi.CommandReminderSnooze, ConversationID: conv,
		Payload: json.RawMessage(`{"reminder_id":"` + shown[1].ID + `","revision":2,"until":"` + now.Add(time.Hour).UTC().Format("2006-01-02T15:04:05.000Z") + `"}`)})
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("POST", "/v1/profiles/default/commands", strings.NewReader(string(body))))
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if left := listed(); len(left) != 0 {
		t.Fatalf("left %+v", left)
	}
	if _, _, err = d.host.Store.CreateReminder(ctx, conv, "third", now); err != nil {
		t.Fatal(err)
	}
	if err = d.host.ShowDueReminders(ctx, now); err != nil {
		t.Fatal(err)
	}
	shown = listed()
	receipt, err := d.client.ReminderKickOff(ctx, "kick-1", conv, shown[0].ID, shown[0].Revision, localapi.ModeFollowUp)
	if err != nil || receipt.Status != localapi.ReceiptAccepted || receipt.WorkID == "" || receipt.Type != localapi.CommandReminderKickOff {
		t.Fatal(receipt, err)
	}
	if again, err := d.client.Receipt(ctx, "kick-1"); err != nil || again.WorkID != receipt.WorkID {
		t.Fatal(again, err)
	}
	if left := listed(); len(left) != 0 {
		t.Fatalf("left %+v", left)
	}
	if status, _ := post(t, d, `{"request_id":"bad","type":"reminder.done","conversation_id":"`+conv+`","payload":{"reminder_id":"x"}}`); status != http.StatusBadRequest {
		t.Fatal(status)
	}
}
