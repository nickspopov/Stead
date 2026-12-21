package provider

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var (
	_ Prewarmer = (*Bridge)(nil)
	_ Prewarmer = (*Router)(nil)
)

func prewarmFixture() Request {
	return Request{Provider: "anthropic", Model: "claude-opus-5-5", System: "system", Messages: []Message{{Role: "user", Text: "hello"}}, Thinking: "high", CacheRetention: "long", Conversation: "c0ffee"}
}

var testBinding = strings.Repeat("ab", 32)

func prewarmDeadline() time.Time { return time.Now().Add(time.Minute) }

func prewarmUsage() map[string]any {
	return map[string]any{"input": 3, "output": 0, "totalTokens": 1003, "cacheRead": 1000, "cacheWrite": 0}
}

func TestPrewarmSupportedModelAllowlist(t *testing.T) {
	for _, tc := range []struct {
		provider, model string
		want            bool
	}{
		{"anthropic", "claude-opus-5-5", true},
		{"anthropic", "claude-opus-5-6", true},
		{"anthropic", "claude-opus-5", false},
		{"anthropic", "claude-opus-5-7", false},
		{"anthropic", "claude-sonnet-5", false},
		{"anthropic", "", false},
		{"openai-codex", "gpt-6.3-astra", false},
		{"kimi-coding", "claude-opus-5-6", false},
		{ClaudeCLIProvider, "claude-opus-5-6", false},
		{AgyProvider, "claude-opus-5-6", false},
	} {
		if got := PrewarmSupportedModel(tc.provider, tc.model); got != tc.want {
			t.Errorf("PrewarmSupportedModel(%q, %q) = %v, want %v", tc.provider, tc.model, got, tc.want)
		}
	}
}

func TestPrewarmSendsTheForegroundRequestOnceWithoutDump(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "capture.json")
	bridge := fakeBridge(t, resultFrame(t, map[string]any{"usage": prewarmUsage()}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)
	bridge.DumpDir = filepath.Join(dir, "dumps")
	router := &Router{Bridge: bridge}
	deadline := prewarmDeadline()
	for _, model := range []string{"claude-opus-5-5", "claude-opus-5-6"} {
		for _, window := range []int{0, 500000} {
			router.ContextWindows = map[string]int{"anthropic/" + model: window}
			req := prewarmFixture()
			req.Model = model
			usage, err := router.Prewarm(context.Background(), req, testBinding, deadline)
			if err != nil || usage != (Usage{Input: 3, TotalTokens: 1003, CacheRead: 1000}) {
				t.Fatalf("model %s window %d: usage %+v err %v", model, window, usage, err)
			}
			raw, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			var seen struct{ Request map[string]any }
			if err = json.Unmarshal(raw, &seen); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"id": "request-1", "method": "prewarm", "provider": req.Provider, "model": req.Model, "system": "system",
				"messages": []any{map[string]any{"role": "user", "text": "hello"}}, "thinking": req.Thinking, "cacheRetention": "long", "conversation": "c0ffee",
				"prewarmBinding": testBinding, "prewarmDeadlineMs": float64(deadline.UnixMilli())}
			if window != 0 {
				want["contextWindow"] = float64(window)
			}
			got, _ := json.Marshal(seen.Request)
			expected, _ := json.Marshal(want)
			if string(got) != string(expected) {
				t.Fatalf("model %s: sent %s, want %s", model, got, expected)
			}
		}
	}
	if _, err := os.Stat(bridge.DumpDir); !os.IsNotExist(err) {
		t.Fatalf("prewarm wrote a request dump: %v", err)
	}
}

func TestPrewarmRefusesRequestsOutsideItsContractWithoutStartingTheBridge(t *testing.T) {
	limit := 1
	binding, deadline := testBinding, prewarmDeadline()
	cases := map[string]func(*Request){
		"no binding":        func(*Request) { binding = "" },
		"uppercase binding": func(*Request) { binding = strings.ToUpper(testBinding) },
		"short binding":     func(*Request) { binding = testBinding[2:] },
		"non-hex binding":   func(*Request) { binding = strings.Repeat("zz", 32) },
		"expired deadline":  func(*Request) { deadline = time.Now().Add(-time.Millisecond) },
		"zero deadline":     func(*Request) { deadline = time.Time{} },
		"claude-cli":        func(r *Request) { r.Provider = ClaudeCLIProvider },
		"agy":               func(r *Request) { r.Provider = AgyProvider },
		"openai-codex":      func(r *Request) { r.Provider, r.Model = "openai-codex", "gpt-6.3-astra" },
		"other provider":    func(r *Request) { r.Provider = "kimi-coding" },
		"other model":       func(r *Request) { r.Model = "claude-sonnet-5" },
		"unlisted opus":     func(r *Request) { r.Model = "claude-opus-5-7" },
		"summary":           func(r *Request) { r.Purpose, r.ToolsDisabled = "summary", true },
		"tools disabled":    func(r *Request) { r.ToolsDisabled = true },
		"output limit":      func(r *Request) { r.MaxOutputTokens = &limit },
		"no conversation":   func(r *Request) { r.Conversation = "" },
		"short retention":   func(r *Request) { r.CacheRetention = "short" },
		"no retention":      func(r *Request) { r.CacheRetention = "none" },
		"default":           func(r *Request) { r.CacheRetention = "" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			capture := filepath.Join(t.TempDir(), "capture.json")
			router := &Router{Bridge: fakeBridge(t, resultFrame(t, map[string]any{"usage": prewarmUsage()}), "FAKE_MODE=capture", "FAKE_CAPTURE="+capture)}
			binding, deadline = testBinding, prewarmDeadline()
			req := prewarmFixture()
			mutate(&req)
			if usage, err := router.Prewarm(context.Background(), req, binding, deadline); err == nil || usage != (Usage{}) {
				t.Fatalf("accepted: %+v %v", usage, err)
			}
			if _, err := os.Stat(capture); !os.IsNotExist(err) {
				t.Fatalf("bridge started: %v", err)
			}
		})
	}
}

func TestPrewarmFailsClosedOnUnexpectedResults(t *testing.T) {
	usage := func(change map[string]any) map[string]any {
		u := prewarmUsage()
		for k, v := range change {
			if v == nil {
				delete(u, k)
			} else {
				u[k] = v
			}
		}
		return map[string]any{"usage": u}
	}
	cases := map[string]string{
		"generated output":   resultFrame(t, usage(map[string]any{"output": 1})),
		"null result":        resultFrame(t, nil),
		"empty result":       resultFrame(t, map[string]any{}),
		"null usage":         resultFrame(t, map[string]any{"usage": nil}),
		"completion result":  resultFrame(t, map[string]any{"text": "", "toolCalls": []any{}, "usage": prewarmUsage()}),
		"extra usage field":  resultFrame(t, usage(map[string]any{"cost": 1})),
		"missing output":     resultFrame(t, usage(map[string]any{"output": nil})),
		"missing cacheRead":  resultFrame(t, usage(map[string]any{"cacheRead": nil})),
		"missing cacheWrite": resultFrame(t, usage(map[string]any{"cacheWrite": nil})),
		"negative input":     resultFrame(t, usage(map[string]any{"input": -1})),
		"fraction":           resultFrame(t, usage(map[string]any{"cacheRead": 1.5})),
		"string":             resultFrame(t, usage(map[string]any{"totalTokens": "1003"})),
		"total mismatch":     resultFrame(t, usage(map[string]any{"totalTokens": 1002})),
		"total above sum":    resultFrame(t, usage(map[string]any{"totalTokens": 1004})),
		"all zero":           resultFrame(t, usage(map[string]any{"input": 0, "totalTokens": 0, "cacheRead": 0})),
		"overflowing sum":    resultFrame(t, usage(map[string]any{"input": int64(math.MaxInt64), "cacheRead": int64(math.MaxInt64), "cacheWrite": 3, "totalTokens": 1})),
		"input above total":  resultFrame(t, usage(map[string]any{"input": 2000, "cacheRead": 0, "cacheWrite": 0, "totalTokens": 1003})),
		"provider failure":   frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "invalid_request", "message": "rejected"}}),
		"no terminal frame":  "",
	}
	for name, response := range cases {
		t.Run(name, func(t *testing.T) {
			if got, err := fakeBridge(t, response).Prewarm(context.Background(), prewarmFixture(), testBinding, prewarmDeadline()); err == nil || got != (Usage{}) {
				t.Fatalf("accepted: %+v %v", got, err)
			}
		})
	}
}

func TestPrewarmNeverRetriesTransientFailures(t *testing.T) {
	dir := t.TempDir()
	count := filepath.Join(dir, "n")
	script := "import sys\nsys.stdin.readline()\nopen(" + jsonString(count) + ", 'a').write('x')\nsys.stdout.write(" +
		jsonString(frame(t, map[string]any{"id": "request-1", "ok": false, "error": map[string]any{"code": "provider_failed", "message": "Provider request failed or was cancelled (HTTP 529, overloaded_error)"}})) + ")\n"
	path := filepath.Join(dir, "bridge.py")
	if err := os.WriteFile(path, []byte(script), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := (&Bridge{Node: boundaryPython(t), Script: path, Env: []string{}}).Prewarm(context.Background(), prewarmFixture(), testBinding, prewarmDeadline())
	calls, _ := os.ReadFile(count)
	if err == nil || !strings.Contains(err.Error(), "overloaded_error") || string(calls) != "x" {
		t.Fatalf("calls %q err %v", calls, err)
	}
}

func TestCompleteReturnsPrewarmBindingOnlyForPrewarmableRequests(t *testing.T) {
	terminal := func(binding any) string {
		return resultFrame(t, map[string]any{"text": "done", "toolCalls": []any{}, "providerData": map[string]any{"signature": "s"}, "prewarmBinding": binding})
	}
	for _, model := range []string{"claude-opus-5-5", "claude-opus-5-6"} {
		req := prewarmFixture()
		req.Model = model
		result, err := fakeBridge(t, terminal(testBinding)).Complete(context.Background(), req)
		if err != nil || result.PrewarmBinding != testBinding || string(result.ProviderData) != `{"signature":"s"}` {
			t.Fatalf("%s: binding lost or leaked: %+v %v", model, result, err)
		}
		if encoded, _ := json.Marshal(result); strings.Contains(string(encoded), testBinding) {
			t.Fatalf("%s: binding serialized: %s", model, encoded)
		}
	}

	absent := resultFrame(t, map[string]any{"text": "done", "toolCalls": []any{}})
	for name, req := range map[string]Request{"opus long": prewarmFixture(), "other model": requestFixture()} {
		if result, err := fakeBridge(t, absent).Complete(context.Background(), req); err != nil || result.PrewarmBinding != "" {
			t.Fatalf("%s: absent binding: %+v %v", name, result, err)
		}
	}
	for name, c := range map[string]struct {
		mutate  func(*Request)
		binding any
	}{
		"other provider":  {func(r *Request) { r.Provider, r.Model = "openai-codex", "gpt-6.3-astra" }, testBinding},
		"other model":     {func(r *Request) { r.Model = "claude-sonnet-5" }, testBinding},
		"short retention": {func(r *Request) { r.CacheRetention = "short" }, testBinding},
		"empty":           {func(*Request) {}, ""},
		"uppercase":       {func(*Request) {}, strings.ToUpper(testBinding)},
		"short":           {func(*Request) {}, testBinding[2:]},
		"number":          {func(*Request) {}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			req := prewarmFixture()
			c.mutate(&req)
			if result, err := fakeBridge(t, terminal(c.binding)).Complete(context.Background(), req); err != nil || result.Text != "done" || result.PrewarmBinding != "" {
				t.Fatalf("invalid binding affected the turn or enabled maintenance: %+v, %v", result, err)
			}
		})
	}
}

func jsonString(s string) string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}
