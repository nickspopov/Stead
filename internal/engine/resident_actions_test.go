package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// fakeTransport records the actions handed to ResidentSend and the
// slack.* calls made through Engine.Slack.
type fakeTransport struct {
	mu     sync.Mutex
	sent   []store.ResidentAction
	epochs []int64
	slack  []string
}

func (f *fakeTransport) wire(e *Engine) {
	e.ResidentSend = func(_ context.Context, a store.ResidentAction, epoch int64) (string, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.sent, f.epochs = append(f.sent, a), append(f.epochs, epoch)
		return "queued", nil
	}
	e.Slack = func(_ context.Context, conversation, method string, _ json.RawMessage) (json.RawMessage, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.slack = append(f.slack, conversation+" "+method)
		return json.RawMessage(`{"queued":true}`), nil
	}
}

// scriptProvider answers each request with the next result.
func scriptProvider(results *[]provider.Result, requests *[]provider.Request) reviewProvider {
	return func(_ context.Context, r provider.Request) (provider.Result, error) {
		*requests = append(*requests, r)
		if len(*results) == 0 {
			return provider.Result{}, errors.New("script exhausted")
		}
		next := (*results)[0]
		*results = (*results)[1:]
		return next, nil
	}
}

const actionCellPrelude = `import json
def t(f, *a, **k):
    try:
        return f(*a, **k)
    except Exception as e:
        return {"error": str(e)}
`

type actionOut struct {
	ID       string `json:"id"`
	Audience string `json:"audience"`
	To       int64  `json:"to"`
	Status   string `json:"status"`
	Error    string `json:"error"`
}

func TestResidentExplicitActionsFromPython(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	transport := &fakeTransport{}
	transport.wire(e)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run := func(key, text string, steps ...provider.Result) {
		t.Helper()
		results = steps
		if _, err := e.RespondInput(ctx, id, key, text); err != nil {
			t.Fatalf("%s: %v", text, err)
		}
	}
	cell := func(id, code string) provider.Result {
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell(id, actionCellPrelude+code)}}
	}

	// Auto mode, thread A: no action, the final answers A.
	run("slack:A:1", "first in thread A", provider.Result{Text: "answer A"})
	if text, post, _, err := e.ResidentFinalPost(ctx, "slack:A:1"); err != nil || !post || text != "answer A" {
		t.Fatalf("thread A final: %q %v %v", text, post, err)
	}
	threadA := inputID(t, e, id, "first in thread A")

	// Auto mode, thread B: an explicit reply, the same call repeated in the
	// cell, a reaction and a refused slack.reply; the final then posts nothing.
	run("slack:B:1", "question in thread B", cell("b1", `out = {
 "reply": t(stead.resident.reply, "hello B"),
 "again": t(stead.resident.reply, "hello B"),
 "react": t(stead.resident.react, "eyes"),
 "slack": t(stead.slack.reply, "legacy"),
 "channel": t(stead.resident.reply, "x", channel="C1"),
 "empty": t(stead.resident.reply, "  "),
 "colons": t(stead.resident.react, ":eyes:"),
 "glyph": t(stead.resident.react, "👍"),
 "tone": t(stead.resident.react, "👍🏽"),
 "alias": t(stead.resident.react, "thumbsup"),
 "custom": t(stead.resident.react, "custom_name"),
 "unknown": t(stead.resident.react, "☃ snow"),
 "misplaced": t(stead.resident.react, "🏽👍"),
 "untoned": t(stead.resident.react, "🚀🏽"),
 "zero": t(stead.resident.reply, "x", to=0),
}
print(json.dumps(out))`), provider.Result{Text: "summary of what I said"})
	var b map[string]actionOut
	decodeCell(t, requests[len(requests)-1], "b1", &b)
	threadB := inputID(t, e, id, "question in thread B")
	if b["reply"].Status != "queued" || b["reply"].Audience != "slack" || b["reply"].To != threadB || b["react"].Status != "queued" {
		t.Fatalf("thread B actions %+v", b)
	}
	if b["again"].Status != "duplicate" || b["again"].ID != b["reply"].ID || b["colons"].Status != "duplicate" || b["colons"].ID != b["react"].ID {
		t.Fatalf("repeated call %+v %+v", b["again"], b["colons"])
	}
	if !strings.Contains(b["unknown"].Error, `unknown emoji "☃ snow"`) {
		t.Fatalf("unknown emoji %+v", b["unknown"])
	}
	for _, name := range []string{"slack", "channel", "empty", "unknown", "misplaced", "untoned", "zero"} {
		if b[name].Error == "" || b[name].Status != "" {
			t.Fatalf("%s accepted: %+v", name, b[name])
		}
	}
	if !strings.Contains(b["slack"].Error, "resident.reply") {
		t.Fatalf("slack.reply refusal %q", b["slack"].Error)
	}
	var sent []string
	for _, a := range transport.sent {
		sent = append(sent, a.Text)
	}
	if strings.Join(sent, " ") != "hello B eyes +1 +1::skin-tone-4 thumbsup custom_name" || len(transport.slack) != 0 {
		t.Fatalf("sent %q slack %v", sent, transport.slack)
	}
	if recorded, err := e.Store.ResidentActions(ctx, id, 0, 100); err != nil || len(recorded) != len(transport.sent) {
		t.Fatalf("recorded %d actions for %d sent: %v", len(recorded), len(transport.sent), err)
	}
	for i, a := range transport.sent {
		if a.InputKey != "slack:B:1" || a.TargetMessageID != threadB || transport.epochs[i] != 1 {
			t.Fatalf("action %d went to %+v at epoch %d", i, a, transport.epochs[i])
		}
	}
	if _, post, completed, err := e.ResidentFinalPost(ctx, "slack:B:1"); err != nil || post || !completed {
		t.Fatalf("thread B final would post after the explicit reply: %v %v", post, err)
	}

	// Manual mode: a local input gets a local reply without the transport,
	// and an unanswered Slack input stays unsent.
	state, err := e.Store.Resident(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	manual := state.Settings
	manual.AutoReply = false
	if err = e.Store.UpdateResidentSettings(ctx, id, 1, state.Settings, manual); err != nil {
		t.Fatal(err)
	}
	results = []provider.Result{cell("l1", `print(json.dumps({"reply": t(stead.resident.reply, "local answer")}))`), {Text: "done"}}
	if _, err = e.Respond(ctx, id, "local question"); err != nil {
		t.Fatal(err)
	}
	var local map[string]actionOut
	decodeCell(t, requests[len(requests)-1], "l1", &local)
	if local["reply"].Status != "recorded" || local["reply"].Audience != "local" || local["reply"].To != inputID(t, e, id, "local question") {
		t.Fatalf("local reply %+v", local)
	}
	run("slack:C:1", "thanks, no answer needed", provider.Result{Text: "prepared but not sent"})
	if _, post, completed, err := e.ResidentFinalPost(ctx, "slack:C:1"); err != nil || post || !completed {
		t.Fatalf("manual final would post: %v %v", post, err)
	}

	// A host event has no direct input: no reaction, a reply without to
	// stays local, and to= reaches only an earlier direct input.
	var hostRow int64
	messages, _ := e.Store.Messages(ctx, id)
	for _, m := range messages {
		if m.Role == "assistant" {
			hostRow = m.ID
		}
	}
	run("task:w1", "[heartbeat pulse] check", cell("h1", fmt.Sprintf(`out = {
 "react": t(stead.resident.react, "eyes"),
 "note": t(stead.resident.reply, "noted"),
 "back": t(stead.resident.reply, "result for A", to=%d),
 "assistant": t(stead.resident.reply, "x", to=%d),
 "missing": t(stead.resident.reply, "x", to=%d),
 "restore": t(stead.resident.restore_routing),
}
print(json.dumps(out))`, threadA, hostRow, 1<<40)), provider.Result{Text: ""})
	var h map[string]actionOut
	decodeCell(t, requests[len(requests)-1], "h1", &h)
	if h["react"].Error == "" || h["note"].Status != "recorded" || h["note"].Audience != "local" || h["note"].To != 0 {
		t.Fatalf("host-event defaults %+v", h)
	}
	if h["back"].Status != "queued" || h["back"].To != threadA {
		t.Fatalf("come-back reply %+v", h["back"])
	}
	if h["assistant"].Error == "" || h["missing"].Error == "" || !strings.Contains(h["restore"].Error, "no backup") {
		t.Fatalf("host-event refusals %+v", h)
	}
	if len(transport.sent) != 7 || transport.sent[6].InputKey != "slack:A:1" {
		t.Fatalf("sent %+v", transport.sent)
	}
}

func TestResidentActionAuthentication(t *testing.T) {
	ctx := context.Background()
	e := taskEngine(t)
	transport := &fakeTransport{}
	transport.wire(e)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ordinary, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, id, "helper", "wait")
	if err != nil {
		t.Fatal(err)
	}
	run, _, err := e.Store.StartResidentRunMessage(ctx, id, store.Message{Role: "user", Text: "hi", Source: store.Source{Kind: "owner", Via: "slack", Relation: "owner"}}, "slack:A:1", 1, false)
	if err != nil {
		t.Fatal(err)
	}
	in := func(runID string) context.Context {
		return context.WithValue(ctx, artifactCellKey{}, artifactCell{toolCallID: "c1", runID: runID})
	}
	call := func(ctx context.Context, caller, method, args string) (actionOut, error) {
		raw, err := e.capability(ctx, caller, method, json.RawMessage(args))
		var out actionOut
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
		return out, err
	}
	for _, caller := range []string{ordinary, child.ID} {
		for _, method := range []string{"resident.reply", "resident.react", "resident.restore_routing"} {
			args := map[string]string{"resident.reply": `{"text":"x"}`, "resident.react": `{"emoji":"x"}`, "resident.restore_routing": `{}`}[method]
			if _, err = call(in(run), caller, method, args); err == nil || !strings.Contains(err.Error(), "only the Resident") {
				t.Fatalf("%s from %s: %v", method, caller, err)
			}
		}
	}
	if _, err = call(ctx, id, "resident.reply", `{"text":"x"}`); err == nil {
		t.Fatal("reply without a cell accepted")
	}
	if _, err = call(in("other-run"), id, "resident.reply", `{"text":"x"}`); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("foreign run: %v", err)
	}
	// slack.reply stays unchanged for an ordinary conversation.
	if _, err = e.capability(in("r"), ordinary, "slack.reply", json.RawMessage(`{"text":"x"}`)); err != nil || len(transport.slack) != 1 {
		t.Fatalf("ordinary slack.reply: %v %v", err, transport.slack)
	}
	first, err := call(in(run), id, "resident.reply", `{"text":"x"}`)
	if err != nil || first.Status != "queued" {
		t.Fatalf("reply: %+v %v", first, err)
	}
	again, err := call(in(run), id, "resident.reply", `{"text":"x"}`)
	if err != nil || again.Status != "duplicate" || again.ID != first.ID || len(transport.sent) != 1 {
		t.Fatalf("repeat: %+v %v, %d sends", again, err, len(transport.sent))
	}
	// Another cell with the same text is a new action.
	if other, err := call(context.WithValue(ctx, artifactCellKey{}, artifactCell{toolCallID: "c2", runID: run}), id, "resident.reply", `{"text":"x"}`); err != nil || other.ID == first.ID || len(transport.sent) != 2 {
		t.Fatalf("second cell: %+v %v", other, err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = call(in(run), id, "resident.reply", `{"text":"y"}`); !errors.Is(err, ErrResidentOff) {
		t.Fatalf("stopping: %v", err)
	}
	if err = e.Store.FinishRun(ctx, run, "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	if err = e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = call(in(run), id, "resident.reply", `{"text":"y"}`); err == nil {
		t.Fatal("finished run of the previous epoch accepted")
	}
	if len(transport.sent) != 2 {
		t.Fatalf("%d sends", len(transport.sent))
	}
}

// After Off and On the Resident restores its routing backup from Python.
func TestResidentRestoreRoutingFromPython(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	e.Config.BoardHome = t.TempDir()
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	setResidentSlack(t, e.Store, id, 1, store.ResidentSlack{DM: true})
	residentOffOn(t, e, id, 1)
	results = []provider.Result{
		{ToolCalls: []provider.ToolCall{reviewCell("r1", actionCellPrelude+`print(json.dumps({"arg": t(stead.resident.restore_routing, dm=True), "ok": t(stead.resident.restore_routing)}))`)}},
		{Text: "restored"},
	}
	if _, err = e.Respond(ctx, id, "please restore the saved Slack routing"); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Arg struct{ Error string }
		OK  struct {
			Slack store.ResidentSlack
		}
	}
	decodeCell(t, requests[len(requests)-1], "r1", &out)
	if out.Arg.Error == "" || out.OK.Slack != (store.ResidentSlack{DM: true}) {
		t.Fatalf("restore %+v", out)
	}
	if state, err := e.Store.Resident(ctx, id); err != nil || state.Epoch != 2 || state.Settings.Slack != (store.ResidentSlack{DM: true}) {
		t.Fatal(state, err)
	}
}

type artifactActionOut struct {
	actionOut
	Kind      string  `json:"kind"`
	Text      string  `json:"text"`
	Artifacts []int64 `json:"artifacts"`
}

// resident.reply shows published artifacts only in the local Chat, and
// resident.action reads the Resident's own actions in full, never another
// conversation's.
func TestResidentReplyArtifactsAndActionRead(t *testing.T) {
	ctx := context.Background()
	var results []provider.Result
	var requests []provider.Request
	e := residentStepEngine(t, filepath.Join(t.TempDir(), "state.sqlite"), &stepMemory{revision: "rev-1"}, scriptProvider(&results, &requests), nil)
	transport := &fakeTransport{}
	transport.wire(e)
	id, err := e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	clip := filepath.Join(t.TempDir(), "clip.mp4")
	if err = os.WriteFile(clip, mp4Fixture("reply-clip"), 0600); err != nil {
		t.Fatal(err)
	}
	cell := func(id, code string) provider.Result {
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell(id, actionCellPrelude+code)}}
	}
	results = []provider.Result{cell("show", `v = stead.artifacts.publish(path=`+strconvQuote(clip)+`)["id"]
out = {
 "show": t(stead.resident.reply, "the clip", artifacts=[v]),
 "again": t(stead.resident.reply, "the clip", artifacts=[v]),
 "plain": t(stead.resident.reply, "the clip"),
 "twice": t(stead.resident.reply, "x", artifacts=[v, v]),
 "empty": t(stead.resident.reply, "x", artifacts=[]),
 "many": t(stead.resident.reply, "x", artifacts=[v, v + 1, v + 2, v + 3, v + 4]),
 "unknown": t(stead.resident.reply, "x", artifacts=[v + 100]),
 "react": t(stead.resident.react, "eyes", artifacts=[v]),
 "long": t(stead.resident.reply, "word " * 100),
}
out["read"] = t(stead.resident.action, out["long"]["id"])
out["shown"] = t(stead.resident.action, out["show"]["id"])
out["missing"] = t(stead.resident.action, "resident/none")
print(json.dumps(out))`), {Text: ""}}
	if _, err = e.Respond(ctx, id, "show me"); err != nil {
		t.Fatal(err)
	}
	var out map[string]artifactActionOut
	decodeCell(t, requests[len(requests)-1], "show", &out)
	show := out["show"]
	if show.Status != "recorded" || show.Audience != "local" || len(show.Artifacts) != 1 {
		t.Fatalf("reply with artifacts %+v", show)
	}
	if out["again"].Status != "duplicate" || out["again"].ID != show.ID || out["plain"].Status != "recorded" || out["plain"].ID == show.ID {
		t.Fatalf("idempotency again %+v plain %+v", out["again"], out["plain"])
	}
	for _, name := range []string{"twice", "empty", "many", "unknown", "react", "missing"} {
		if out[name].Error == "" || out[name].Status != "" {
			t.Fatalf("%s accepted: %+v", name, out[name])
		}
	}
	if read := out["read"]; read.Text != strings.Repeat("word ", 100) || read.Kind != "message" || read.ID != out["long"].ID || read.Artifacts == nil || len(read.Artifacts) != 0 {
		t.Fatalf("read long action %+v", read)
	}
	if shown := out["shown"]; len(shown.Artifacts) != 1 || shown.Artifacts[0] != show.Artifacts[0] || shown.Text != "the clip" {
		t.Fatalf("read action with artifacts %+v", shown)
	}

	results = []provider.Result{cell("slack", fmt.Sprintf(`print(json.dumps({"reply": t(stead.resident.reply, "the clip", artifacts=[%d])}))`, show.Artifacts[0])), {Text: ""}}
	if _, err = e.RespondInput(ctx, id, "slack:A:1", "send it here"); err != nil {
		t.Fatal(err)
	}
	var slack map[string]artifactActionOut
	decodeCell(t, requests[len(requests)-1], "slack", &slack)
	if !strings.Contains(slack["reply"].Error, "resident.reply: artifacts play only in the local Chat; Slack replies carry text only") || len(transport.sent) != 0 {
		t.Fatalf("Slack reply with artifacts %+v, sent %+v", slack["reply"], transport.sent)
	}

	args, _ := json.Marshal(map[string]string{"id": show.ID})
	if raw, err := e.capability(ctx, id, "resident.action", args); err != nil || !strings.Contains(string(raw), `"text":"the clip"`) {
		t.Fatalf("read outside a cell %s %v", raw, err)
	}
	ordinary, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.capability(ctx, ordinary, "resident.action", args); err == nil {
		t.Fatal("another conversation read the Resident's action")
	}
}
