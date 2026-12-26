package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/store"
)

func TestOwnerInstructionsAPIAndGateway(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()

	// Capability is advertised.
	info, err := d.client.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !slices.Contains(info.Capabilities, localapi.CapabilityOwnerInstructions) {
		t.Fatalf("missing capability %q in %v", localapi.CapabilityOwnerInstructions, info.Capabilities)
	}

	// Empty read returns rev 0 and max_chars 8000.
	got, err := d.client.OwnerInstructions(ctx)
	if err != nil {
		t.Fatalf("OwnerInstructions: %v", err)
	}
	if got.Text != "" || got.Revision != 0 || got.MaxChars != store.MaxOwnerInstructionsRunes {
		t.Fatalf("unexpected initial view: %+v", got)
	}

	// Save advances revision.
	saved, err := d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text:     "Write concisely.",
		Revision: 0,
	})
	if err != nil {
		t.Fatalf("SaveOwnerInstructions: %v", err)
	}
	if saved.Text != "Write concisely." || saved.Revision != 1 || saved.MaxChars != store.MaxOwnerInstructionsRunes {
		t.Fatalf("unexpected saved view: %+v", saved)
	}

	// Stale revision is refused with 409 conflict; stored text stays intact.
	_, err = d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text:     "Stale overwrite",
		Revision: 0,
	})
	var apiErr *localclient.Error
	if !errors.As(err, &apiErr) || apiErr.Code != localapi.CodeConflict {
		t.Fatalf("expected conflict error, got %v", err)
	}
	afterConflict, err := d.client.OwnerInstructions(ctx)
	if err != nil || afterConflict != saved {
		t.Fatalf("after conflict: got %+v, err %v", afterConflict, err)
	}

	// Validation errors return 400 invalid_request.
	for _, bad := range []string{strings.Repeat("x", store.MaxOwnerInstructionsRunes+1), "bad\x00nul"} {
		_, err = d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{Text: bad, Revision: 1})
		if !errors.As(err, &apiErr) || apiErr.Code != localapi.CodeInvalidRequest {
			t.Fatalf("expected invalid_request for %q, got %v", bad[:min(len(bad), 20)], err)
		}
	}

	// Web gateway serves GET and POST /v1/profiles/default/instructions.
	gw, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "gw-test"})
	if err != nil {
		t.Fatalf("NewGatewayHandler: %v", err)
	}
	ts := httptest.NewServer(gw)
	defer ts.Close()

	resp, err := http.Get(ts.URL + "/v1/profiles/default/instructions")
	if err != nil {
		t.Fatalf("gateway GET: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("gateway GET status %d", resp.StatusCode)
	}
	var gwView localapi.OwnerInstructionsView
	if err := json.NewDecoder(resp.Body).Decode(&gwView); err != nil {
		t.Fatalf("gateway GET decode: %v", err)
	}
	if gwView != saved {
		t.Fatalf("gateway GET mismatch: got %+v, want %+v", gwView, saved)
	}

	body, _ := json.Marshal(localapi.OwnerInstructionsRequest{Text: "Updated via gateway.", Revision: 1})
	postResp, err := http.Post(ts.URL+"/v1/profiles/default/instructions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("gateway POST: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway POST status %d", postResp.StatusCode)
	}
	var gwSaved localapi.OwnerInstructionsView
	if err := json.NewDecoder(postResp.Body).Decode(&gwSaved); err != nil {
		t.Fatalf("gateway POST decode: %v", err)
	}
	if gwSaved.Text != "Updated via gateway." || gwSaved.Revision != 2 {
		t.Fatalf("gateway POST unexpected: %+v", gwSaved)
	}

	// Unreadable stored record returns 500 internal error, never empty.
	if err := d.host.Engine.Store.PutState(ctx, store.OwnerInstructionsKey, json.RawMessage(`{"text":"x","revision":1,"bad":true}`)); err != nil {
		t.Fatal(err)
	}
	_, err = d.client.OwnerInstructions(ctx)
	if !errors.As(err, &apiErr) || apiErr.Code != "internal" || apiErr.Details["reason"] != localapi.ReasonDamaged {
		t.Fatalf("expected damaged internal error on unreadable record, got %v", err)
	}

	// replace_damaged succeeds on a damaged record.
	replaced, err := d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text:           "Recovered instructions.",
		ReplaceDamaged: true,
	})
	if err != nil {
		t.Fatalf("replace_damaged on damaged record: %v", err)
	}
	if replaced.Text != "Recovered instructions." || replaced.Revision != 1 {
		t.Fatalf("unexpected replaced view: %+v", replaced)
	}

	// replace_damaged is refused with 409 conflict on a healthy record.
	_, err = d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text:           "Bypass attempt",
		ReplaceDamaged: true,
	})
	if !errors.As(err, &apiErr) || apiErr.Code != localapi.CodeConflict {
		t.Fatalf("expected conflict for replace_damaged on healthy record, got %v", err)
	}
	after, err := d.client.OwnerInstructions(ctx)
	if err != nil || after != replaced {
		t.Fatalf("healthy record modified by replace_damaged: got %+v, err %v", after, err)
	}
}
