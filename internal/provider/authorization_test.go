package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBridgeValidateAuthorizationUsesReadinessMethodAndBoundary(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "request.json")
	b := fakeBridge(t, resultFrame(t, map[string]any{}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	if err := b.ValidateAuthorization(context.Background(), "kimi-coding", "k3", "high"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Request struct{ Method, Provider, Model, Thinking string }
	}
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Request.Method != "validateAuthorization" || got.Request.Provider != "kimi-coding" || got.Request.Model != "k3" || got.Request.Thinking != "high" {
		t.Fatalf("authorization options lost: %+v", got)
	}
	b = fakeBridge(t, frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "auth_required", "message": "Explicit configuration required"}}))
	if err := b.ValidateAuthorization(context.Background(), "kimi-coding", "k3", ""); err == nil {
		t.Fatal("missing authorization ignored")
	}
}
