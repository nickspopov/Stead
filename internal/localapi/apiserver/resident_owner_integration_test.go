package apiserver

import (
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestResidentOwnerChangesReachClient(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := startDaemon(t)
	ctx := t.Context()
	events := rawEvents(t, d.socket, "")
	for line := ""; line != ": connected\n"; {
		var err error
		line, err = events.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}
	}
	view, err := d.client.ResidentSettings(ctx)
	if err != nil || view.Mode != "absent" {
		t.Fatal(view.Mode, err)
	}
	receipt, err := d.client.ResidentCreate(ctx, "new-resident", localapi.ResidentCreatePayload{Name: "Resident", Provider: "anthropic", Model: "claude-test", ConfirmOn: true, Settings: view.Settings})
	if err != nil {
		t.Fatal(err)
	}
	check := func(mode string) {
		t.Helper()
		if p := nextResidentChange(t, events); p.Mode != mode || p.Epoch != 1 {
			t.Fatalf("want %s, got %+v", mode, p)
		}
	}
	check("on")
	view, err = d.client.ResidentSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	view.Settings.AutoReply = false
	if _, err = d.client.ResidentSave(ctx, localapi.ResidentSettingsRequest{Revision: view.Revision, Settings: view.Settings}); err != nil {
		t.Fatal(err)
	}
	check("on")
	if _, err = d.client.ResidentMode(ctx, localapi.ResidentModeRequest{ID: receipt.ConversationID, Epoch: 1, Mode: "off", Confirm: true}); err != nil {
		t.Fatal(err)
	}
	check("stopping")
	check("off")
	list, err := d.client.Conversations(ctx, "", 25, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range list.Conversations {
		if c.ID == receipt.ConversationID {
			if c.Resident == nil || c.Resident.Mode != "off" || c.Writable || c.LastRun != nil {
				t.Fatalf("unexpected conversation after Off: %+v", c)
			}
			return
		}
	}
	t.Fatal("Resident missing after Off")
}
