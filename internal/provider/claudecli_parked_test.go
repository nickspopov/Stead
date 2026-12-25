package provider

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The engine appends a goal notice to the newest row of each request and keeps
// the notices it already sent on their rows for the rest of the run.
const (
	goalNotice     = "\n\n[host goal-status] Goal: finish the sum; 0 tokens."
	nextGoalNotice = "\n\n[host goal-status] Goal: finish the sum; 1150 tokens."
)

func pids(rows []fakeLog) []int {
	var out []int
	for _, raw := range logged(rows, "pid") {
		var pid int
		_ = json.Unmarshal(raw, &pid)
		if !slices.Contains(out, pid) {
			out = append(out, pid)
		}
	}
	return out
}

func assertGone(t *testing.T, rows []fakeLog) {
	t.Helper()
	for _, pid := range pids(rows) {
		if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
			t.Fatalf("fake CLI %d still exists: %v", pid, err)
		}
	}
}

// recordStep appends what the engine records for a result: the assistant row,
// call rows, and one tool row per call.
func recordStep(messages []Message, r Result, output func(ToolCall) string) []Message {
	messages = append(messages, Message{Role: "assistant", Text: r.Text, ProviderData: r.ProviderData})
	for _, call := range r.ToolCalls {
		messages = append(messages, Message{Role: "assistant", ToolCallID: call.ID, ToolName: call.Name, Arguments: string(call.Arguments)})
	}
	for _, call := range r.ToolCalls {
		messages = append(messages, Message{Role: "tool", ToolCallID: call.ID, ToolName: call.Name, Text: output(call)})
	}
	return messages
}

func kernelOutput(call ToolCall) string {
	if strings.Contains(string(call.Arguments), "6*7") {
		return `{"stdout": "42\n"}`
	}
	return `{"stdout": "43\n"}`
}

func conversationRequest(messages []Message) Request {
	req := claudeRequest(messages...)
	req.Conversation = "c1"
	return req
}

// hostFrames returns the permission answers and tools/call results sent to the CLI.
func hostFrames(rows []fakeLog) (permissions []map[string]any, served []string) {
	for _, raw := range logged(rows, "frame") {
		var frame struct {
			Type     string `json:"type"`
			Response struct {
				Response map[string]any `json:"response"`
			} `json:"response"`
		}
		_ = json.Unmarshal(raw, &frame)
		inner := frame.Response.Response
		if frame.Type != "control_response" || inner == nil {
			continue
		}
		if inner["behavior"] != nil {
			permissions = append(permissions, inner)
		}
		if mcp, ok := inner["mcp_response"].(map[string]any); ok {
			if result, ok := mcp["result"].(map[string]any); ok && result["content"] != nil {
				for _, c := range result["content"].([]any) {
					served = append(served, c.(map[string]any)["text"].(string))
				}
			}
		}
	}
	return permissions, served
}

func TestClaudeCLIParkedProcessServesStepsFromCache(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
	first, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || len(first.ToolCalls) != 1 || first.Usage.CacheRead != 0 {
		t.Fatalf("first = %+v, %v", first, err)
	}
	if parked := cli.Parked(); len(parked) != 1 || parked[0].Conversation != "c1" {
		t.Fatalf("parked = %+v", parked)
	}
	messages = recordStep(messages, first, kernelOutput)
	second, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || len(second.ToolCalls) != 1 || string(second.ToolCalls[0].Arguments) != `{"code":"print(42+1)"}` {
		t.Fatalf("second = %+v, %v", second, err)
	}
	if second.Usage == nil || second.Usage.CacheRead != 1072 || second.Usage.CacheWrite != 78 {
		t.Fatalf("second usage = %+v", second.Usage)
	}
	messages = recordStep(messages, second, kernelOutput)
	third, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || third.Text != "43" || len(third.ToolCalls) != 0 || third.Usage.CacheRead != 1150 {
		t.Fatalf("third = %+v, %v", third, err)
	}
	// A new run on the same conversation continues the finished CLI turn.
	messages = append(recordStep(messages, third, nil), Message{Role: "user", Text: "Reply with exactly: bye"})
	fourth, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || fourth.Text != "bye" || fourth.Usage.CacheRead != 1228 {
		t.Fatalf("fourth = %+v, %v", fourth, err)
	}
	rows := logs()
	if len(logged(rows, "argv")) != 1 {
		t.Fatalf("started %d processes, want one parked process", len(logged(rows, "argv")))
	}
	permissions, served := hostFrames(rows)
	if len(permissions) != 2 || permissions[0]["behavior"] != "allow" || permissions[0]["updatedInput"].(map[string]any)["code"] != "print(6*7)" {
		t.Fatalf("permissions = %v", permissions)
	}
	if len(served) != 2 || served[0] != `{"stdout": "42\n"}` || served[1] != `{"stdout": "43\n"}` {
		t.Fatalf("served = %q", served)
	}
	var native struct {
		Message claudeNative `json:"message"`
	}
	if json.Unmarshal(second.ProviderData, &native); native.Message.ClaudeCodeVersion != "2.1.332" {
		t.Fatalf("resumed step lost the CLI version: %s", second.ProviderData)
	}
	cli.Close()
	if len(cli.Parked()) != 0 {
		t.Fatalf("parked after Close = %+v", cli.Parked())
	}
	assertGone(t, rows)
}

func TestClaudeCLIParkedDivergenceStartsFresh(t *testing.T) {
	for name, change := range map[string]func([]Message, *Request){
		"host message": func(m []Message, req *Request) {
			req.Messages = append(m, Message{Role: "user", Text: "[bash-done] Also print 2."})
		},
		"owner's and host's message": func(m []Message, req *Request) {
			req.Messages = append(m, Message{Role: "user", Text: "[bash-done]"}, Message{Role: "user", Text: "Also print 2.", Owner: true})
		},
		"owner's message like a command": func(m []Message, req *Request) {
			req.Messages = append(m, Message{Role: "user", Text: "See this.", Owner: true}, Message{Role: "user", Text: " /tmp/x is broken", Owner: true})
		},
		"compaction": func(m []Message, req *Request) {
			req.Messages = append([]Message{{Role: "user", Text: "Summary: the user asked for 6*7."}}, m[1:]...)
		},
		"thinking change": func(m []Message, req *Request) { req.Thinking = "high" },
		"rewritten row": func(m []Message, req *Request) {
			req.Messages = slices.Clone(m)
			req.Messages[0].Text = "Use python_repl"
		},
	} {
		t.Run(name, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, "parked")
			messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
			first, err := cli.Complete(context.Background(), conversationRequest(messages))
			if err != nil {
				t.Fatal(err)
			}
			firstPID := pids(logs())[0]
			req := conversationRequest(recordStep(messages, first, kernelOutput))
			change(req.Messages, &req)
			if _, err = cli.Complete(context.Background(), req); err != nil {
				t.Fatal(err)
			}
			rows := logs()
			if len(logged(rows, "argv")) != 2 {
				t.Fatalf("processes = %d, want a cold start", len(logged(rows, "argv")))
			}
			if err = syscall.Kill(firstPID, 0); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("stale process %d survived: %v", firstPID, err)
			}
			if permissions, _ := hostFrames(rows); len(permissions) != 0 {
				t.Fatalf("stale process got permissions %v", permissions)
			}
			if n := modelRequests(perProcess(rows)[0]); n != 1 {
				t.Fatalf("stale process got %d messages", n)
			}
			cli.Close()
			assertGone(t, rows)
		})
	}
}

func TestClaudeCLIParkedCancelAndCrashDiscard(t *testing.T) {
	for _, fixture := range []string{"stall", "crash"} {
		t.Run(fixture, func(t *testing.T) {
			cli, logs := fakeClaudeCLI(t, fixture)
			messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
			first, err := cli.Complete(context.Background(), conversationRequest(messages))
			if err != nil {
				t.Fatal(err)
			}
			messages = recordStep(messages, first, kernelOutput)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if fixture == "stall" {
				time.AfterFunc(300*time.Millisecond, cancel)
			}
			started := time.Now()
			_, err = cli.Complete(ctx, conversationRequest(messages))
			switch {
			case fixture == "stall" && !errors.Is(err, context.Canceled):
				t.Fatalf("err = %v", err)
			case fixture == "crash" && (err == nil || !strings.Contains(err.Error(), "claude_cli_exited")):
				t.Fatalf("err = %v", err)
			case time.Since(started) > 5*time.Second:
				t.Fatalf("step took %s", time.Since(started))
			}
			if len(cli.Parked()) != 0 {
				t.Fatalf("parked = %+v", cli.Parked())
			}
			assertGone(t, logs())
			// The next step cold-starts from the recorded history.
			if _, err = cli.Complete(context.Background(), conversationRequest(messages)); err != nil {
				t.Fatal(err)
			}
			if n := len(logged(logs(), "argv")); n != 2 {
				t.Fatalf("processes = %d", n)
			}
			cli.Close()
			assertGone(t, logs())
		})
	}
}

func TestClaudeCLIParkedEvictionIdleAndClose(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	cli.MaxParked = 1
	ctx := context.Background()
	req := conversationRequest(nil)
	if _, err := cli.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	firstPID := pids(logs())[0]
	req.Conversation = "c2"
	if _, err := cli.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	if parked := cli.Parked(); len(parked) != 1 || parked[0].Conversation != "c2" {
		t.Fatalf("parked = %+v", parked)
	}
	if err := syscall.Kill(firstPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("evicted process %d survived: %v", firstPID, err)
	}
	cli.EvictIdle()
	if len(cli.Parked()) != 1 {
		t.Fatal("a fresh process was reaped as idle")
	}
	cli.IdleTimeout = time.Millisecond
	time.Sleep(5 * time.Millisecond)
	cli.EvictIdle()
	if len(cli.Parked()) != 0 {
		t.Fatalf("parked = %+v", cli.Parked())
	}
	assertGone(t, logs())
	// After Close (daemon shutdown) a finished step reaps its process instead of parking it.
	cli.Close()
	req.Conversation = "c3"
	if _, err := cli.Complete(ctx, req); err != nil {
		t.Fatal(err)
	}
	if len(cli.Parked()) != 0 {
		t.Fatalf("parked after Close = %+v", cli.Parked())
	}
	assertGone(t, logs())
}

func TestClaudeCLIParkedReusesProcessWithGoalNotices(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
	first, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	messages = recordStep(messages, first, kernelOutput)
	messages[len(messages)-1].Text += goalNotice
	second, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	messages = recordStep(messages, second, kernelOutput)
	messages[len(messages)-1].Text += nextGoalNotice
	third, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || third.Text != "43" || third.Usage.CacheRead != 1150 {
		t.Fatalf("third = %+v, %v", third, err)
	}
	rows := logs()
	if n := len(logged(rows, "argv")); n != 1 {
		t.Fatalf("processes = %d, want one parked process across goal steps", n)
	}
	if _, served := hostFrames(rows); len(served) != 2 || served[0] != `{"stdout": "42\n"}`+goalNotice || served[1] != `{"stdout": "43\n"}`+nextGoalNotice {
		t.Fatalf("served = %q", served)
	}
	// A new run does not re-apply the previous run's notices, so its history
	// no longer extends what the process saw.
	recorded := recordStep(messages, third, nil)
	for i := range recorded {
		recorded[i].Text, _, _ = strings.Cut(recorded[i].Text, "\n\n[host goal-status] ")
	}
	if _, err = cli.Complete(ctx, conversationRequest(append(recorded, Message{Role: "user", Text: "Reply with exactly: bye"}))); err != nil {
		t.Fatal(err)
	}
	if n := len(logged(logs(), "argv")); n != 2 {
		t.Fatalf("processes = %d, want a cold start for the next run", n)
	}
	cli.Close()
	assertGone(t, logs())
}

// unexpected.jsonl is parked.jsonl with a synthetic error result written after
// the tool boundary, while the process is parked.
func TestClaudeCLIParkedUnexpectedOutputStartsFresh(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "unexpected")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
	first, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	firstPID := pids(logs())[0]
	// Let the reader buffer the frame the fake writes after message_stop.
	time.Sleep(300 * time.Millisecond)
	if _, err = cli.Complete(ctx, conversationRequest(recordStep(messages, first, kernelOutput))); err != nil {
		t.Fatal(err)
	}
	rows := logs()
	if len(logged(rows, "argv")) != 2 {
		t.Fatalf("processes = %d, want a cold start", len(logged(rows, "argv")))
	}
	if err = syscall.Kill(firstPID, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("diverged process %d survived: %v", firstPID, err)
	}
	if permissions, _ := hostFrames(rows); len(permissions) != 0 {
		t.Fatalf("diverged process got permissions %v", permissions)
	}
}
