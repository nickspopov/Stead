package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
)

func TestReminderCapabilities(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	if err := e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	caller, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "caller", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	target, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "target", CWD: dir, CreatorID: caller.ID})
	if err != nil {
		t.Fatal(err)
	}
	call := func(id, method string, args map[string]any) (json.RawMessage, error) {
		raw, _ := json.Marshal(args)
		return e.capability(ctx, id, method, raw)
	}
	at := time.Now().Add(time.Hour).Format(time.RFC3339)
	args := map[string]any{"text": " renew the certificate ", "at": at}
	var first, again reminderView
	raw, err := call(target.ID, "reminders.create", args)
	if err != nil || json.Unmarshal(raw, &first) != nil || first.Text != "renew the certificate" || first.State != store.ReminderWaiting || first.Existing {
		t.Fatalf("%s %v", raw, err)
	}
	raw, err = call(target.ID, "reminders.create", args)
	if err != nil || json.Unmarshal(raw, &again) != nil || again.ID != first.ID || !again.Existing {
		t.Fatalf("repeat %s %v", raw, err)
	}
	for _, bad := range []map[string]any{
		{"text": "", "at": at}, {"text": strings.Repeat("é", 501), "at": at}, {"text": "x", "at": "2030-01-01T09:00:00"},
		{"text": "x", "at": time.Now().Add(-time.Minute).Format(time.RFC3339)}, {"text": "x", "at": "2300-01-01T00:00:00Z"}, {"text": "x", "at": "1500-01-01T00:00:00Z"}, {"text": "x", "at": at, "kind": "once"},
	} {
		if raw, err := call(target.ID, "reminders.create", bad); err == nil {
			t.Fatalf("accepted %v: %s", bad, raw)
		}
	}
	child, err := e.Tasks.Spawn(ctx, caller.ID, "child", "do not execute")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = call(child.ID, "reminders.create", args); err == nil || !strings.Contains(err.Error(), "subagent") {
		t.Fatal("a subagent set a reminder:", err)
	}

	// Deleting the conversation would lose the reminder unseen.
	if _, err = call(caller.ID, "sessions.delete", map[string]any{"id": target.ID}); err == nil || !strings.Contains(err.Error(), first.ID) || !strings.Contains(err.Error(), "renew the certificate") {
		t.Fatal(err)
	}
	if item, err := e.Sessions.Get(ctx, target.ID); err != nil || item.Status != "active" {
		t.Fatal("a refused deletion changed the session:", item, err)
	}
	if _, err = call(target.ID, "reminders.cancel", map[string]any{"reminder_id": first.ID}); err != nil {
		t.Fatal(err)
	}
	if raw, err = call(target.ID, "reminders.list", map[string]any{}); err != nil || string(raw) != "[]" {
		t.Fatalf("%s %v", raw, err)
	}
	// A cancelled reminder can be set anew, and its creator may cancel it.
	again = reminderView{}
	raw, err = call(target.ID, "reminders.create", args)
	if err != nil || json.Unmarshal(raw, &again) != nil || again.ID == first.ID || again.Existing {
		t.Fatalf("%s %v", raw, err)
	}
	// The agent closes only what the owner has seen, and only its own.
	if _, err = call(target.ID, "reminders.done", map[string]any{"reminder_id": again.ID}); err == nil || !strings.Contains(err.Error(), "waiting") {
		t.Fatal(err)
	}
	soon, _, err := e.Store.CreateReminder(ctx, target.ID, "seen", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.ShowDueReminders(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err = call(caller.ID, "reminders.done", map[string]any{"reminder_id": soon.ID}); err == nil {
		t.Fatal("closed a foreign reminder")
	}
	if _, err = call(target.ID, "reminders.done", map[string]any{"reminder_id": soon.ID}); err == nil || !strings.Contains(err.Error(), "has not written") {
		t.Fatal("closed a reminder the owner has not answered:", err)
	}
	if err = e.Store.Append(ctx, target.ID, store.Message{Role: "user", Text: "ok, let's do it", Source: store.Source{Kind: "owner"}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if raw, err = call(target.ID, "reminders.done", map[string]any{"reminder_id": soon.ID}); err != nil || !strings.Contains(string(raw), `"state":"done"`) {
			t.Fatalf("%s %v", raw, err)
		}
	}
	own, err := call(caller.ID, "reminders.create", args)
	if err != nil || json.Unmarshal(own, &first) != nil {
		t.Fatal(err)
	}
	if _, err = call(target.ID, "reminders.cancel", map[string]any{"reminder_id": first.ID}); err == nil {
		t.Fatal("cancelled a foreign reminder")
	}
	if _, err = call(caller.ID, "reminders.cancel", map[string]any{"reminder_id": again.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = call(caller.ID, "sessions.delete", map[string]any{"id": target.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.Reminder(ctx, again.ID); err == nil {
		t.Fatal("purge kept the reminder")
	}
}
