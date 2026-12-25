package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// sentMessages returns the content of the user messages sent to the CLI, and how
// many permissions were answered before each.
func sentMessages(rows []fakeLog) (contents []string, permissions []int) {
	answered := 0
	for _, raw := range logged(rows, "frame") {
		var frame struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		_ = json.Unmarshal(raw, &frame)
		if strings.Contains(string(raw), `"behavior"`) {
			answered++
		}
		if frame.Type == "user" {
			contents, permissions = append(contents, string(frame.Message.Content)), append(permissions, answered)
		}
	}
	return contents, permissions
}

// Messages of the owner that came while Python ran go to the parked process,
// before the result, and the steps after it still find it.
func TestClaudeCLIOwnerMessageKeepsProcess(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "parked")
	ctx := context.Background()
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1.", Owner: true}}
	first, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	messages = append(recordStep(messages, first, kernelOutput),
		Message{Role: "user", Text: "Look here.", Images: json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`), Owner: true},
		Message{Role: "user", Text: "And be quick.", Owner: true})
	second, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || len(second.ToolCalls) != 1 || second.Usage.CacheRead != 1072 {
		t.Fatalf("second = %+v, %v", second, err)
	}
	messages = recordStep(messages, second, kernelOutput)
	third, err := cli.Complete(ctx, conversationRequest(messages))
	if err != nil || third.Text != "43" {
		t.Fatalf("third = %+v, %v", third, err)
	}
	rows := logs()
	contents, permissions := sentMessages(rows)
	if len(logged(rows, "argv")) != 1 || len(contents) != 2 || permissions[1] != 0 {
		t.Fatalf("%d processes, messages %q after %v permissions", len(logged(rows, "argv")), contents, permissions)
	}
	look, image, quick := strings.Index(contents[1], "Look here."), strings.Index(contents[1], "aW1hZ2U="), strings.Index(contents[1], "And be quick.")
	if look < 0 || image < look || quick < image || strings.Contains(contents[1], "tool_result") {
		t.Fatalf("message = %s", contents[1])
	}
	if _, served := hostFrames(rows); len(served) != 2 || served[0] != `{"stdout": "42\n"}` {
		t.Fatalf("served = %q", served)
	}
}

// A CLI that would answer the message in a turn of its own is replaced before
// its request is over: the step has one answer, to the whole history.
func TestClaudeCLIOwnerMessageLeftOut(t *testing.T) {
	for _, stored := range []bool{true, false} {
		cli, logs := fakeClaudeCLI(t, "parked", "FAKE_CLAUDE_HOLDS_MESSAGES=1")
		req := conversationRequest([]Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}})
		if stored {
			cli.Sessions, req.Conversation = sessionStore(t)
			cli.Home = t.TempDir()
		}
		first, err := cli.Complete(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		req.Messages = append(recordStep(req.Messages, first, kernelOutput), Message{Role: "user", Text: "Be quick.", Owner: true})
		if _, err = cli.Complete(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		processes := perProcess(logs())
		if len(processes) != 2 || flag(argvOf(processes[1]), "--resume") != "" {
			t.Fatalf("stored %v: %d processes", stored, len(processes))
		}
		contents, _ := sentMessages(processes[1])
		if last := contents[len(contents)-1]; !strings.Contains(last, "tool_result") || !strings.Contains(last, "Be quick.") {
			t.Fatalf("stored %v: replayed %q", stored, contents)
		}
		cli.Close()
		assertGone(t, logs())
	}
}

// The answer itself shows a left-out message when the CLI does not announce
// its request. A refusal and a failure stay what they are: nothing is sent again.
func TestClaudeCLIOwnerMessageLeftOutUnannounced(t *testing.T) {
	recorded, err := os.ReadFile(filepath.Join("testdata", "claude", "parked.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	first, rest, _ := strings.Cut(string(recorded), `"type":"message_stop"`)
	before, _, _ := strings.Cut(rest, `"status":"requesting"`)
	before = before[:strings.LastIndex(before, "\n")+1]
	answer := strings.Join(slices.DeleteFunc(strings.SplitAfter(rest, "\n"), func(line string) bool {
		return strings.Contains(line, `"status":"requesting"`) || strings.Contains(line, `"type":"message_start"`)
	}), "")
	refusal := before + `{"type":"assistant","error":"invalid_request","message":{"id":"msg_cli","model":"<synthetic>","role":"assistant","content":[],"stop_reason":"refusal"}}` + "\n"
	limit := before + `{"type":"assistant","error":"rate_limit","api_error_status":429,"api_error":"usage_limit_reached","message":{"id":"msg_cli","model":"<synthetic>","role":"assistant","content":[]}}` + "\n" +
		`{"type":"result","subtype":"success","is_error":true,"result":"limit"}` + "\n"
	for name, test := range map[string]struct {
		rest, failure string
		processes     int
	}{
		"answer":  {answer, "", 2},
		"refusal": {refusal, "provider_refusal", 1},
		"limit":   {limit, "usage limit", 1},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := filepath.Join(t.TempDir(), "unannounced.jsonl")
			if err := os.WriteFile(fixture, []byte(first+`"type":"message_stop"`+test.rest), 0o600); err != nil {
				t.Fatal(err)
			}
			cli, logs := fakeClaudeCLI(t, fixture, "FAKE_CLAUDE_HOLDS_MESSAGES=1")
			messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
			result, err := cli.Complete(context.Background(), conversationRequest(messages))
			if err != nil {
				t.Fatal(err)
			}
			messages = append(recordStep(messages, result, kernelOutput), Message{Role: "user", Text: "Be quick.", Owner: true})
			_, err = cli.Complete(context.Background(), conversationRequest(messages))
			if test.failure == "" && err != nil || test.failure != "" && (err == nil || !strings.Contains(err.Error(), test.failure)) {
				t.Fatalf("err = %v", err)
			}
			if processes := perProcess(logs()); len(processes) != test.processes {
				t.Fatalf("%d processes", len(processes))
			}
		})
	}
}

// A Stop after the message was sent leaves nothing that could answer it; the
// next run replays it from the history.
func TestClaudeCLIStopAfterOwnerMessage(t *testing.T) {
	cli, logs := fakeClaudeCLI(t, "stall")
	messages := []Message{{Role: "user", Text: "Use python_repl to print 6*7, then add 1."}}
	first, err := cli.Complete(context.Background(), conversationRequest(messages))
	if err != nil {
		t.Fatal(err)
	}
	messages = append(recordStep(messages, first, kernelOutput), Message{Role: "user", Text: "Be quick.", Owner: true})
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	if _, err = cli.Complete(ctx, conversationRequest(messages)); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	assertGone(t, logs())
	if contents, _ := sentMessages(logs()); len(contents) != 2 || !strings.Contains(contents[1], "Be quick.") {
		t.Fatalf("messages = %q", contents)
	}
	if _, err = cli.Complete(context.Background(), conversationRequest(messages)); err != nil {
		t.Fatal(err)
	}
	processes := perProcess(logs())
	if contents, _ := sentMessages(processes[len(processes)-1]); len(processes) != 2 || !strings.Contains(strings.Join(contents, ""), "Be quick.") {
		t.Fatalf("%d processes, replayed %q", len(processes), contents)
	}
}

// With native tools a message beside a python_repl result is one step too; one
// that comes before a native call has run still stops the call.
func TestClaudeCLIOwnerMessageWithNativeTools(t *testing.T) {
	message := Message{Role: "user", Text: "Be quick.", Owner: true}
	f := (&nativeFixture{}).init(`["Read"]`)
	f.say("m1", pythonUse).hook("PreToolUse", claudeToolName, "toolu_py", read).wait().ask(pythonAsk).stop("tool_use").wait().ask(pythonCall).wait().answer("toolu_py", false, `"42"`)
	f.say("m2", `{"type":"text","text":"Done."}`).stop("end_turn").result()
	r, logs := newNativeRun(t, f, "Read")
	r.must()
	r.history = append(r.history, message)
	if second := r.must(); second.Text != "Done." || processes(logs()) != 1 || goneOn(logs()) != 1 {
		t.Fatalf("second = %+v, %d processes, went on %d times", second, processes(logs()), goneOn(logs()))
	}
	if contents, _ := sentMessages(logs()); len(contents) != 2 || !strings.Contains(contents[1], "Be quick.") {
		t.Fatalf("messages = %q", contents)
	}

	r, logs = newNativeRun(t, waiting(), "Artifact")
	r.must()
	r.history = append(r.history, message)
	r.must()
	if processes(logs()) != 2 || slices.Contains(hookDecisions(perProcess(logs())[0]), "allow") {
		t.Fatalf("%d processes, decisions %q", processes(logs()), hookDecisions(logs()))
	}
}
