package provider

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// Opt-in: uses the owner's logged-in agy CLI and its allowance. agy state goes
// to a throw-away data dir per process.
func TestAgyReal(t *testing.T) {
	if os.Getenv("STEAD_TEST_AGY") != "1" {
		t.Skip("set STEAD_TEST_AGY=1 to call the real agy CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	agy := &Agy{Command: "agy", Env: AgyEnvironment(os.Environ()), MCPCommand: []string{os.Args[0]}}
	defer agy.Close()
	if err := agy.ValidateAuthorization(ctx, AgyProvider, "gemini-4-neon", "low"); err != nil {
		t.Fatal(err)
	}
	req := Request{Provider: AgyProvider, Model: "gemini-4-neon", Thinking: "low", Conversation: "real",
		System:   "You are Stead. Your only tool is python_repl; use it for every computation. End every final answer with the word CANARY-5521.",
		Messages: []Message{{Role: "user", Text: "Run print(1234*5678) with python_repl, then quote the kernel's output exactly."}}}
	// The mock kernel output cannot be computed, so quoting it proves the tool ran.
	marker := "kernel-" + randomID()
	var result Result
	calls := 0
	for step := 0; step < 6; step++ {
		var err error
		if result, err = agy.Complete(ctx, req); err != nil {
			t.Fatal(err)
		}
		t.Logf("step %d: text=%q calls=%+v usage=%+v", step, result.Text, result.ToolCalls, result.Usage)
		if len(result.ToolCalls) == 0 {
			break
		}
		calls++
		req.Messages = recordStep(req.Messages, result, func(ToolCall) string { return marker + "\n" })
	}
	if calls == 0 || !strings.Contains(result.Text, marker) || !strings.Contains(result.Text, "CANARY-5521") || result.Usage == nil {
		t.Fatalf("final = %+v", result)
	}
}
