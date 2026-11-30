package provider

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func catalogFixture() []Model {
	return []Model{
		{Provider: "openai-codex", ID: "shared", Name: "Codex", ContextWindow: 200000, Input: []string{"text", "image"}, Reasoning: true},
		{Provider: "kimi-coding", ID: "shared", Name: "Kimi", ContextWindow: 100000, Input: []string{"text"}, Reasoning: true},
		{Provider: "kimi-coding", ID: "unique", Name: "Unique", ContextWindow: 100000, Input: []string{"text"}},
	}
}

func TestBridgeModelsUsesCatalogMethodWithoutCompletionPayload(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "request.json")
	b := fakeBridge(t, resultFrame(t, catalogFixture()), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	models, err := b.Models(context.Background())
	if err != nil || len(models) != 3 || !models[0].Reasoning || models[0].Input[1] != "image" {
		t.Fatalf("catalog lost fields: %+v %v", models, err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Request map[string]any }
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Request) != 2 || got.Request["method"] != "models" || got.Request["id"] != "request-1" {
		t.Fatalf("unexpected catalog request: %+v", got.Request)
	}
}

func TestBridgeResolveModelRequiresExactUnambiguousSelector(t *testing.T) {
	b := fakeBridge(t, resultFrame(t, catalogFixture()))
	cases := []struct{ selector, provider, model string }{
		{"openai-codex/shared", "openai-codex", "shared"},
		{"kimi-coding/shared", "kimi-coding", "shared"},
		{"unique", "kimi-coding", "unique"},
		{"shared", "", ""}, {"Unique", "", ""}, {" unique", "", ""},
		{"kimi-coding", "", ""}, {"unknown/unique", "", ""}, {"", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.selector, func(t *testing.T) {
			provider, model, err := b.ResolveModel(context.Background(), tc.selector)
			if (err != nil) != (tc.provider == "") || provider != tc.provider || model != tc.model {
				t.Fatalf("resolved %q as %s/%s: %v", tc.selector, provider, model, err)
			}
		})
	}
}

func TestBridgeModelsRejectsMalformedCatalogAndPropagatesFailures(t *testing.T) {
	duplicate := catalogFixture()
	duplicate = append(duplicate, duplicate[0])
	for name, value := range map[string]any{
		"null": nil, "object": map[string]any{}, "wrong element": []any{"model"},
		"incomplete": []Model{{Provider: "kimi-coding", ID: "k3"}}, "duplicate": duplicate,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := fakeBridge(t, resultFrame(t, value)).Models(context.Background()); err == nil {
				t.Fatal("invalid catalog accepted")
			}
		})
	}
	b := fakeBridge(t, frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "failed", "message": "failed"}}))
	if _, _, err := b.ResolveModel(context.Background(), "unique"); err == nil {
		t.Fatal("catalog failure ignored")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := b.Models(ctx); err != context.Canceled {
		t.Fatalf("catalog cancellation lost: %v", err)
	}
}

func TestBridgeTransmitsThinkingAndToolResultImages(t *testing.T) {
	capture := filepath.Join(t.TempDir(), "request.json")
	b := fakeBridge(t, resultFrame(t, map[string]any{"text": "image", "toolCalls": []any{}}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	req := requestFixture()
	req.Thinking = "high"
	req.Messages = []Message{{Role: "tool", ToolCallID: "image-call", ToolName: "python_repl", Text: "attached", Images: json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`)}}
	if _, err := b.Complete(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	var got struct{ Request Request }
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Request.Thinking != "high" || len(got.Request.Messages) != 1 || got.Request.Messages[0].Role != "tool" {
		t.Fatalf("thinking or tool role dropped: %+v", got.Request)
	}
	var images []struct{ MimeType, Data string }
	if err := json.Unmarshal(got.Request.Messages[0].Images, &images); err != nil || len(images) != 1 || images[0].MimeType != "image/png" || images[0].Data != "aW1hZ2U=" {
		t.Fatalf("tool image bytes dropped: %+v %v", images, err)
	}
}
