package provider

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Opt-in: uses the owner's logged-in claude CLI and its subscription allowance.
func TestClaudeCLIReal(t *testing.T) {
	if os.Getenv("STEAD_TEST_CLAUDE_CLI") != "1" {
		t.Skip("set STEAD_TEST_CLAUDE_CLI=1 to call the real claude CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cli := &ClaudeCLI{Command: "claude", Env: ClaudeCLIEnvironment(os.Environ())}
	status, err := cli.Status(ctx)
	if err != nil || !status.LoggedIn {
		t.Fatalf("status = %+v, %v", status, err)
	}
	if !status.Tested {
		t.Logf("claude %s is not the tested version %s", status.Version, ClaudeCLITestedVersion)
	}
	req := Request{Provider: ClaudeCLIProvider, Model: "haiku", Thinking: "low", System: "You are Stead. Your only tool is python_repl; use it for every computation.",
		Messages: []Message{{Role: "user", Text: "Compute 1234*5678 with python_repl, then tell me the kernel's output."}}}
	first, err := cli.Complete(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ToolCalls) != 1 || first.Usage == nil {
		t.Fatalf("first = %+v", first)
	}
	call := first.ToolCalls[0]
	req.Messages = append(req.Messages,
		Message{Role: "assistant", Text: first.Text, ProviderData: first.ProviderData},
		Message{Role: "assistant", ToolCallID: call.ID, ToolName: call.Name, Arguments: string(call.Arguments)},
		Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Text: "7006652"})
	second, err := cli.Complete(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(second.ToolCalls) != 0 || !strings.Contains(strings.ReplaceAll(second.Text, ",", ""), "7006652") || second.Usage == nil {
		t.Fatalf("second = %+v", second)
	}
	t.Logf("usage first=%+v second=%+v", *first.Usage, *second.Usage)
}

// Opt-in: a real python_repl loop on one parked process must read the prompt
// cache on every step after the first.
func TestClaudeCLIRealParked(t *testing.T) {
	if os.Getenv("STEAD_TEST_CLAUDE_CLI") != "1" {
		t.Skip("set STEAD_TEST_CLAUDE_CLI=1 to call the real claude CLI")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	cli := &ClaudeCLI{Command: "claude", Env: ClaudeCLIEnvironment(os.Environ())}
	defer cli.Close()
	python := boundaryPython(t)
	req := Request{Provider: ClaudeCLIProvider, Model: "haiku", Conversation: "real", System: "You are Stead. Your only tool is python_repl; use it for every computation, one call per message.",
		Messages: []Message{{Role: "user", Text: "Use python_repl to print 1234*5678. After you see the output, use python_repl again to print that number plus 1. Then reply with the final number."}}}
	var usage []Usage
	final := ""
	for step := 0; step < 6 && final == ""; step++ {
		result, err := cli.Complete(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		if result.Usage == nil {
			t.Fatalf("step %d without usage", step)
		}
		usage = append(usage, *result.Usage)
		if parked := cli.Parked(); len(parked) != 1 {
			t.Fatalf("parked = %+v", parked)
		}
		if len(result.ToolCalls) == 0 {
			final = result.Text
			break
		}
		req.Messages = append(req.Messages, Message{Role: "assistant", Text: result.Text, ProviderData: result.ProviderData})
		for _, call := range result.ToolCalls {
			req.Messages = append(req.Messages, Message{Role: "assistant", ToolCallID: call.ID, ToolName: call.Name, Arguments: string(call.Arguments)})
		}
		for _, call := range result.ToolCalls {
			var args struct{ Code string }
			_ = json.Unmarshal(call.Arguments, &args)
			out, _ := exec.CommandContext(ctx, python, "-c", args.Code).CombinedOutput()
			req.Messages = append(req.Messages, Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Text: string(out)})
		}
	}
	t.Logf("usage per step: %+v", usage)
	if !strings.Contains(strings.ReplaceAll(final, ",", ""), "7006653") {
		t.Fatalf("no final answer with 7006653 after %d steps: %q", len(usage), final)
	}
	if len(usage) < 3 {
		t.Fatalf("only %d steps", len(usage))
	}
	for i, u := range usage[1:] {
		if u.CacheRead == 0 {
			t.Fatalf("step %d read no cache: %+v", i+2, u)
		}
	}
}
