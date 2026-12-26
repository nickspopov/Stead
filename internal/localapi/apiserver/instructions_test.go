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

func ptr(s string) *string { return &s }

func TestOwnerInstructionsAPIAndRawValidation(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()

	info, err := d.client.Info(ctx)
	if err != nil {
		t.Fatalf("Info: %v", err)
	}
	if !slices.Contains(info.Capabilities, localapi.CapabilityOwnerInstructions) {
		t.Fatalf("missing capability %q", localapi.CapabilityOwnerInstructions)
	}

	got, err := d.client.OwnerInstructions(ctx)
	if err != nil || got.Text != "" {
		t.Fatalf("initial read: got %+v, err %v", got, err)
	}

	saved, err := d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text: "Write concisely.",
		Base: ptr(""),
	})
	if err != nil || saved.Text != "Write concisely." {
		t.Fatalf("save: got %+v, err %v", saved, err)
	}

	// Stale base -> 409 conflict; stored text stays intact.
	var apiErr *localclient.Error
	_, err = d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text: "Stale overwrite",
		Base: ptr(""),
	})
	if !errors.As(err, &apiErr) || apiErr.Code != localapi.CodeConflict {
		t.Fatalf("expected conflict, got %v", err)
	}

	// Web gateway serves GET and POST, and rejects every malformed raw HTTP body without touching stored text.
	gw, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "gw-test"})
	if err != nil {
		t.Fatalf("NewGatewayHandler: %v", err)
	}
	ts := httptest.NewServer(gw)
	defer ts.Close()

	badBodies := []struct {
		name string
		body []byte
	}{
		{"missing_text", []byte(`{"base":"Write concisely."}`)},
		{"missing_base", []byte(`{"text":"x"}`)},
		{"null_text", []byte(`{"text":null,"base":"Write concisely."}`)},
		{"duplicate_text", []byte(`{"text":"a","text":"b","base":"Write concisely."}`)},
		{"duplicate_base", []byte(`{"text":"a","base":"x","base":"Write concisely."}`)},
		{"unknown_field", []byte(`{"text":"a","base":"Write concisely.","extra":1}`)},
		{"invalid_utf8", []byte("{\"text\":\"\xff\",\"base\":\"Write concisely.\"}")},
		{"lone_high_surrogate", []byte(`{"text":"\uD800","base":"Write concisely."}`)},
		{"lone_low_surrogate", []byte(`{"text":"\uDC00","base":"Write concisely."}`)},
		{"trailing_bracket", []byte(`{"text":"a","base":"Write concisely."}]`)},
		{"too_long", []byte(`{"text":"` + strings.Repeat("x", store.MaxOwnerInstructionsRunes+1) + `","base":"Write concisely."}`)},
		{"nul_char", []byte(`{"text":"bad\u0000nul","base":"Write concisely."}`)},
	}
	for _, tc := range badBodies {
		resp, err := http.Post(ts.URL+"/v1/profiles/default/instructions", "application/json", bytes.NewReader(tc.body))
		if err != nil {
			t.Fatalf("%s: post: %v", tc.name, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", tc.name, resp.StatusCode)
		}
	}
	// Stored text must be completely untouched after all bad POSTs.
	afterBad, err := d.client.OwnerInstructions(ctx)
	if err != nil || afterBad.Text != "Write concisely." {
		t.Fatalf("bad POST mutated stored text: %+v, err %v", afterBad, err)
	}

	// Valid surrogate pair (emoji) via gateway succeeds.
	postResp, err := http.Post(ts.URL+"/v1/profiles/default/instructions", "application/json", bytes.NewReader([]byte(`{"text":"Clear \uD83D\uDE00","base":"Write concisely."}`)))
	if err != nil {
		t.Fatalf("gateway POST: %v", err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Fatalf("gateway POST status %d", postResp.StatusCode)
	}
	var gwSaved localapi.OwnerInstructionsView
	if err := json.NewDecoder(postResp.Body).Decode(&gwSaved); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if gwSaved.Text != "Clear 😀" {
		t.Fatalf("unexpected gateway saved text: %q", gwSaved.Text)
	}

	// Damaged record returns 500 with reason=damaged; base:null repairs it; base:null on healthy -> 409.
	if err := d.host.Engine.Store.PutState(ctx, store.OwnerInstructionsKey, json.RawMessage(`{"text":"x","bad":true}`)); err != nil {
		t.Fatal(err)
	}
	_, err = d.client.OwnerInstructions(ctx)
	if !errors.As(err, &apiErr) || apiErr.Code != "internal" || apiErr.Details["reason"] != localapi.ReasonDamaged {
		t.Fatalf("expected damaged internal error, got %v", err)
	}
	repaired, err := d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text: "Recovered.",
		Base: nil,
	})
	if err != nil || repaired.Text != "Recovered." {
		t.Fatalf("repair: got %+v, err %v", repaired, err)
	}
	_, err = d.client.SaveOwnerInstructions(ctx, localapi.OwnerInstructionsRequest{
		Text: "Bypass",
		Base: nil,
	})
	if !errors.As(err, &apiErr) || apiErr.Code != localapi.CodeConflict {
		t.Fatalf("repair on healthy expected conflict, got %v", err)
	}
}
