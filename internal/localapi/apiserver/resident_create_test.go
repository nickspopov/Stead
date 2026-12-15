package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/store"
)

func TestResidentCreateCommand(t *testing.T) {
	d := startDaemon(t)
	t.Setenv("HOME", t.TempDir())
	ctx := context.Background()
	settings := store.DefaultResidentSettings()
	settings.MergeFanIn = 4
	payload := func(change func(map[string]any)) json.RawMessage {
		p := map[string]any{"name": "Resident", "provider": "anthropic", "model": "claude-test", "confirm_on": true, "settings": settings}
		if change != nil {
			change(p)
		}
		raw, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	create := func(request, conversation string, raw json.RawMessage) (localapi.Receipt, error) {
		return d.client.Command(ctx, localapi.Command{RequestID: request, Type: localapi.CommandResidentCreate, ConversationID: conversation, Payload: raw})
	}
	ordinary, err := d.client.CreateConversation(ctx, "c-1", localapi.CreateConversationPayload{Name: "ordinary"})
	if err != nil {
		t.Fatal(err)
	}
	invalid := map[string]func() (localapi.Receipt, error){
		"conversation": func() (localapi.Receipt, error) { return create("bad-1", ordinary.ConversationID, payload(nil)) },
		"no-confirm": func() (localapi.Receipt, error) {
			return create("bad-2", "", payload(func(p map[string]any) { p["confirm_on"] = false }))
		},
		"no-model": func() (localapi.Receipt, error) {
			return create("bad-3", "", payload(func(p map[string]any) { delete(p, "model") }))
		},
		"unknown-field": func() (localapi.Receipt, error) {
			return create("bad-4", "", payload(func(p map[string]any) { p["cwd"] = "/" }))
		},
		"bad-settings": func() (localapi.Receipt, error) {
			return create("bad-5", "", payload(func(p map[string]any) { p["settings"] = store.ResidentSettings{} }))
		},
		"no-name": func() (localapi.Receipt, error) {
			return create("bad-6", "", payload(func(p map[string]any) { p["name"] = " " }))
		},
		"non-api": func() (localapi.Receipt, error) {
			return create("bad-7", "", payload(func(p map[string]any) { p["provider"] = "test" }))
		},
	}
	for name, call := range invalid {
		if _, err := call(); apiCode(err) != localapi.CodeInvalidRequest {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, ok, err := d.client.Resident(ctx); ok || err != nil {
		t.Fatalf("rejected creates made a Resident: %t %v", ok, err)
	}

	first, err := create("res-1", "", payload(nil))
	if err != nil || first.Status != localapi.ReceiptSettled || first.Type != localapi.CommandResidentCreate || first.ConversationID == "" {
		t.Fatalf("create %+v %v", first, err)
	}
	if resident, ok, err := d.client.Resident(ctx); err != nil || !ok || resident.ID != first.ConversationID || resident.Mode != "on" || resident.Epoch != 1 {
		t.Fatalf("resident %+v %t %v", resident, ok, err)
	}
	if again, err := create("res-1", "", payload(nil)); err != nil || !again.Duplicate || again.ConversationID != first.ConversationID {
		t.Fatalf("retry %+v %v", again, err)
	}
	if _, err = create("res-1", "", payload(func(p map[string]any) { p["model"] = "claude-other" })); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("same request, other payload: %v", err)
	}
	_, err = create("res-2", "", payload(nil))
	var apiErr *localclient.Error
	if !errors.As(err, &apiErr) || apiErr.Status != 409 || apiErr.Details["reason"] != localapi.ReasonResidentExists || apiErr.Details["resident_id"] != first.ConversationID {
		t.Fatalf("second Resident: %v", err)
	}
	if r, err := d.client.Receipt(ctx, "res-2"); err != nil || r.Status != localapi.ReceiptRejected {
		t.Fatalf("second receipt %+v %v", r, err)
	}

	if err = d.host.Engine.BeginResidentStop(ctx, first.ConversationID, 1); err != nil {
		t.Fatal(err)
	}
	if err = d.host.Engine.FinishResidentStop(ctx, first.ConversationID, 1); err != nil {
		t.Fatal(err)
	}
	model, _ := json.Marshal(localapi.ModelSetPayload{Provider: "openai-codex", Model: "gpt-test"})
	if _, err = d.client.Command(ctx, localapi.Command{RequestID: "m-off", Type: localapi.CommandModelSet, ConversationID: first.ConversationID, Payload: model}); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("model.set while Off: %v", err)
	}
}
