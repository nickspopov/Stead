package provider

import (
	"context"
	"testing"
)

func TestBridgePreservesReportedUsageAndDistinguishesUnknownFromZero(t *testing.T) {
	for name, usage := range map[string]map[string]any{
		"reported": {"input": 12, "output": 7, "totalTokens": 31},
		"zero":     {"input": 0, "output": 0, "totalTokens": 0},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := fakeBridge(t, resultFrame(t, map[string]any{"text": "done", "toolCalls": []any{}, "usage": usage})).Complete(context.Background(), requestFixture())
			if err != nil || result.Usage == nil || result.Usage.Input != int64(usage["input"].(int)) || result.Usage.Output != int64(usage["output"].(int)) || result.Usage.TotalTokens != int64(usage["totalTokens"].(int)) {
				t.Fatalf("reported counts were changed or lost: %+v %v", result, err)
			}
		})
	}
	cached := map[string]any{"input": 2, "output": 7, "totalTokens": 40, "cacheRead": 30, "cacheWrite": 1}
	result, err := fakeBridge(t, resultFrame(t, map[string]any{"text": "done", "toolCalls": []any{}, "usage": cached})).Complete(context.Background(), requestFixture())
	if err != nil || result.Usage == nil || *result.Usage != (Usage{Input: 2, Output: 7, TotalTokens: 40, CacheRead: 30, CacheWrite: 1}) {
		t.Fatalf("cache counts were changed or lost: %+v %v", result, err)
	}
	for _, terminal := range []map[string]any{
		{"text": "unknown", "toolCalls": []any{}},
		{"text": "unknown", "toolCalls": []any{}, "usage": nil},
	} {
		result, err := fakeBridge(t, resultFrame(t, terminal)).Complete(context.Background(), requestFixture())
		if err != nil || result.Usage != nil {
			t.Fatalf("unknown usage became known: %+v %v", result, err)
		}
	}
}

func TestBridgeRejectsMalformedTokenUsage(t *testing.T) {
	for name, usage := range map[string]any{
		"empty":      map[string]any{},
		"missing":    map[string]any{"input": 1, "output": 2},
		"null field": map[string]any{"input": nil, "output": 2, "totalTokens": 2},
		"negative":   map[string]any{"input": -1, "output": 2, "totalTokens": 1},
		"fraction":   map[string]any{"input": 1.5, "output": 2, "totalTokens": 4},
		"string":     map[string]any{"input": "1", "output": 2, "totalTokens": 3},
		"cache read": map[string]any{"input": 1, "output": 2, "totalTokens": 3, "cacheRead": -1},
		"cache type": map[string]any{"input": 1, "output": 2, "totalTokens": 3, "cacheWrite": "1"},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := fakeBridge(t, resultFrame(t, map[string]any{"text": "partial", "toolCalls": []any{}, "usage": usage})).Complete(context.Background(), requestFixture())
			if err == nil || result.Text != "" || result.Usage != nil {
				t.Fatalf("invalid usage exposed partial success: %+v %v", result, err)
			}
		})
	}
}

func TestBridgeReturnsServedModel(t *testing.T) {
	result, err := fakeBridge(t, resultFrame(t, map[string]any{"text": "done", "toolCalls": []any{}, "servedModel": "fallback"})).Complete(context.Background(), requestFixture())
	if err != nil || result.ServedModel != "fallback" {
		t.Fatalf("served model lost: %+v %v", result, err)
	}
}
