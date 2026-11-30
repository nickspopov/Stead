package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestBridgeMaxOutputTokensOptionalAndForwarded(t *testing.T) {
	for name, cap := range map[string]int{"normal": 0, "bounded": 8192} {
		t.Run(name, func(t *testing.T) {
			capture := filepath.Join(t.TempDir(), "request.json")
			b := fakeBridge(t, resultFrame(t, map[string]any{"text": "summary", "toolCalls": []any{}}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
			req := requestFixture()
			if cap != 0 {
				req.MaxOutputTokens = &cap
				req.Purpose = "summary"
				req.ToolsDisabled = true
			}
			if _, err := b.Complete(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			raw, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ Request map[string]json.RawMessage }
			if err := json.Unmarshal(raw, &got); err != nil {
				t.Fatal(err)
			}
			purpose, bounded := got.Request["purpose"]
			if (cap == 0 && bounded) || (cap != 0 && string(purpose) != `"summary"`) {
				t.Fatalf("unexpected purpose: %s", purpose)
			}
			value, exists := got.Request["maxOutputTokens"]
			if cap == 0 {
				if exists {
					t.Fatal("normal request changed generation default")
				}
			} else {
				var n int
				if json.Unmarshal(value, &n) != nil || n != cap {
					t.Fatalf("cap not forwarded: %s", value)
				}
			}
		})
	}
}

func TestBridgeRejectsInvalidMaxOutputTokensBeforeProcessStart(t *testing.T) {
	for _, cap := range []int{0, -1, 1 << 53} {
		req := requestFixture()
		req.MaxOutputTokens = &cap
		_, err := (&Bridge{Node: "must-not-start"}).Complete(context.Background(), req)
		if err == nil || err.Error() != "maxOutputTokens must be a positive safe integer" {
			t.Fatalf("cap %d: %v", cap, err)
		}
	}
}

func TestBridgeRejectsUnknownOrToolEnabledPurposeBeforeProcessStart(t *testing.T) {
	for _, req := range []Request{{Purpose: "other", ToolsDisabled: true}, {Purpose: "summary"}} {
		_, err := (&Bridge{Node: "must-not-start"}).Complete(context.Background(), req)
		if err == nil || err.Error() != "purpose must be summary with tools disabled, or omitted" {
			t.Fatalf("invalid purpose accepted: %v", err)
		}
	}
}
