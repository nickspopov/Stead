package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func modelHistoryEnvelope() json.RawMessage {
	return json.RawMessage(`{ "version": 1, "provider": "kimi-coding", "model": "k3", "message": {"role":"assistant","provider":"kimi-coding","model":"k3","api":"anthropic-messages","content":[{"type":"text","text":"prior answer"},{"type":"thinking","thinking":"private reasoning","thinkingSignature":"opaque-signature"}],"stopReason":"stop"} }`)
}

func TestProjectProviderDataTargetsRecordedModel(t *testing.T) {
	raw := modelHistoryEnvelope()
	original := bytes.Clone(raw)
	for _, tc := range []struct {
		name, provider, model string
		preserve              bool
	}{
		{"same provider and model", "kimi-coding", "k3", true},
		{"different provider and model", "openai-codex", "gpt-6-astra", false},
		{"different model", "kimi-coding", "another-model", false},
		{"different provider", "other-provider", "k3", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := projectProviderData(raw, tc.provider, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			if tc.preserve {
				if !bytes.Equal(got, raw) {
					t.Fatalf("same-model metadata changed: %s", got)
				}
			} else if got != nil {
				t.Fatalf("foreign metadata was forwarded: %s", got)
			}
			if !bytes.Equal(raw, original) {
				t.Fatal("projection mutated source metadata")
			}
		})
	}
	got, err := projectProviderData(nil, "openai-codex", "gpt-6-astra")
	if err != nil || got != nil {
		t.Fatalf("canonical-only history: %s, %v", got, err)
	}
}

func TestProjectProviderDataRejectsMalformedMetadata(t *testing.T) {
	for name, raw := range malformedModelHistory() {
		t.Run(name, func(t *testing.T) {
			for _, target := range [][2]string{{"kimi-coding", "k3"}, {"openai-codex", "gpt-6-astra"}} {
				if _, err := projectProviderData(raw, target[0], target[1]); err == nil {
					t.Fatalf("malformed metadata accepted for %v: %s", target, raw)
				}
			}
		})
	}
}

func malformedModelHistory() map[string]json.RawMessage {
	return map[string]json.RawMessage{
		"invalid JSON":           json.RawMessage(`{"version":`),
		"null":                   json.RawMessage(`null`),
		"unknown version":        json.RawMessage(`{"version":2,"provider":"kimi-coding","model":"k3","message":{}}`),
		"missing provider":       json.RawMessage(`{"version":1,"model":"k3","message":{}}`),
		"missing model":          json.RawMessage(`{"version":1,"provider":"kimi-coding","message":{}}`),
		"missing message":        json.RawMessage(`{"version":1,"provider":"kimi-coding","model":"k3"}`),
		"mismatched inner model": json.RawMessage(`{"version":1,"provider":"kimi-coding","model":"k3","message":{"role":"assistant","provider":"kimi-coding","model":"other","api":"anthropic-messages","content":[],"stopReason":"stop"}}`),
		"invalid content type":   json.RawMessage(`{"version":1,"provider":"kimi-coding","model":"k3","message":{"role":"assistant","provider":"kimi-coding","model":"k3","api":"anthropic-messages","content":{},"stopReason":"stop"}}`),
	}
}

func modelHistoryEngine(t *testing.T, p provider.Client, providerName, modelName string) (*Engine, string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: p, Config: Config{Provider: providerName, Model: modelName}}
	t.Cleanup(func() { _ = e.Close(); _ = db.Close() })
	id, err := e.StartConversation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, id
}

func TestRespondProjectsHistoryWithoutChangingStoredRecords(t *testing.T) {
	for _, tc := range []struct {
		name, provider, model string
		preserve              bool
	}{
		{"same model", "kimi-coding", "k3", true},
		{"switched to Astra", "openai-codex", "gpt-6-astra", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			calls := 0
			raw := modelHistoryEnvelope()
			seed := []store.Message{
				{Role: "user", Text: "original input"},
				{Role: "assistant", Text: "prior answer", ProviderData: raw},
				{Role: "assistant", ToolCallID: "old-cell", ToolName: "python_repl", Arguments: `{"code":"print(42)"}`},
				{Role: "tool", ToolCallID: "old-cell", ToolName: "python_repl", Text: `{"stdout":"42\n"}`},
			}
			p := reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
				calls++
				if req.Provider != tc.provider || req.Model != tc.model {
					t.Fatalf("wrong target: %+v", req)
				}
				if len(req.Messages) != len(seed)+1 {
					t.Fatalf("lost canonical history: %+v", req.Messages)
				}
				for i, original := range seed {
					got := req.Messages[i]
					if got.Role != original.Role || got.Text != original.Text || got.ToolCallID != original.ToolCallID || got.ToolName != original.ToolName || got.Arguments != original.Arguments {
						t.Fatalf("canonical history changed at %d: %+v", i, got)
					}
					if tc.preserve {
						if !bytes.Equal(got.ProviderData, original.ProviderData) {
							t.Fatalf("opaque data changed at %d", i)
						}
					} else if got.ProviderData != nil {
						t.Fatalf("foreign opaque data forwarded at %d", i)
					}
				}
				return provider.Result{Text: "new answer"}, nil
			})
			e, id := modelHistoryEngine(t, p, tc.provider, tc.model)
			if _, err := e.Store.AppendBatch(ctx, id, seed); err != nil {
				t.Fatal(err)
			}
			before, err := e.Store.Messages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			answer, err := e.Respond(ctx, id, "continue")
			if err != nil {
				t.Fatal(err)
			}
			if answer != "new answer" || calls != 1 {
				t.Fatalf("answer=%q calls=%d", answer, calls)
			}
			after, err := e.Store.Messages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before)+2 || !reflect.DeepEqual(after[:len(before)], before) {
				t.Fatalf("stored history changed: before=%+v after=%+v", before, after)
			}
		})
	}
}

func TestRespondRejectsMalformedHistoryBeforeProviderCall(t *testing.T) {
	for name, raw := range malformedModelHistory() {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			calls := 0
			p := reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
				calls++
				return provider.Result{Text: "must not run"}, nil
			})
			e, id := modelHistoryEngine(t, p, "openai-codex", "gpt-6-astra")
			if err := e.Store.Append(ctx, id, store.Message{Role: "assistant", Text: "preserve me", ProviderData: raw}); err != nil {
				t.Fatal(err)
			}
			before, err := e.Store.Messages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = e.Respond(ctx, id, "continue"); err == nil {
				t.Fatal("malformed history accepted")
			}
			if calls != 0 {
				t.Fatal("provider invoked before metadata rejection")
			}
			after, err := e.Store.Messages(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != len(before)+1 || !reflect.DeepEqual(after[:len(before)], before) {
				t.Fatal("failed projection changed stored history")
			}
		})
	}
}
