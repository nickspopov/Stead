package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBridgeValidateModelSendsEffectiveOptions(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "request.json")
	b := fakeBridge(t, resultFrame(t, map[string]any{}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	if err := b.ValidateModel(context.Background(), "kimi-coding", "k3", "max"); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Request struct{ Method, Provider, Model, Thinking string }
	}
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Request.Method != "validateModel" || got.Request.Provider != "kimi-coding" || got.Request.Model != "k3" || got.Request.Thinking != "max" {
		t.Fatalf("effective options lost: %+v", got)
	}
}

func TestBridgeValidateModelRejectsMalformedResultAndPropagatesError(t *testing.T) {
	for name, value := range map[string]any{"null": nil, "array": []any{}, "field": map[string]any{"ignored": true}} {
		t.Run(name, func(t *testing.T) {
			if err := fakeBridge(t, resultFrame(t, value)).ValidateModel(context.Background(), "kimi-coding", "k3", "high"); err == nil {
				t.Fatal("malformed validation result accepted")
			}
		})
	}
	b := fakeBridge(t, frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "unsupported_thinking", "message": "unsupported"}}))
	if err := b.ValidateModel(context.Background(), "kimi-coding", "k3", "off"); err == nil {
		t.Fatal("unsupported thinking accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.ValidateModel(ctx, "kimi-coding", "k3", ""); err != context.Canceled {
		t.Fatalf("validation cancellation lost: %v", err)
	}
}
