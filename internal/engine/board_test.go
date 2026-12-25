package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/boardsource"
	"github.com/nickspopov/stead/internal/kernel"
)

type boardEvents struct{ events []Event }

func (b *boardEvents) Observe(event Event) { b.events = append(b.events, event) }

func TestBoardWriteReadStateClearAndChildReadOnly(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	observed := &boardEvents{}
	e.Observer = observed
	call := func(id, method, args string) (map[string]any, error) {
		t.Helper()
		raw, err := e.capability(ctx, id, method, json.RawMessage(args))
		if err != nil {
			return nil, err
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("%s: %s", method, raw)
		}
		return out, nil
	}
	if got, err := call(parent, "board.read", `{}`); err != nil || got["revision"].(float64) != 0 {
		t.Fatalf("unwritten board %v %v", got, err)
	}
	got, err := call(parent, "board.write", `{"title":"Plan","template":"todo","data":{"groups":[]}}`)
	if err != nil || got["revision"].(float64) != 1 || got["scope"] != "conversation" {
		t.Fatalf("write %v %v", got, err)
	}
	if err := e.SetBoardState(ctx, parent, 1, json.RawMessage(`{"done":{"a":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err = call(parent, "board.write", `{"title":"Plan","html":"<p>hi</p>"}`); err != nil {
		t.Fatal(err)
	}
	board, err := e.ReadBoard(ctx, parent)
	if err != nil || board.Revision != 2 || board.HTML != "<p>hi</p>" || board.Template != "" || string(board.State) != `{"done":{"a":true}}` {
		t.Fatalf("write must replace content and keep state: %+v %v", board, err)
	}
	if _, err = call(parent, "board.write", `{"html":"<p>x</p>","reset_state":true}`); err != nil {
		t.Fatal(err)
	}
	if board, _ = e.ReadBoard(ctx, parent); string(board.State) != `{}` {
		t.Fatalf("reset_state kept %s", board.State)
	}

	child, err := spawnWithRole(t, e, parent, `{"name":"c","prompt":"x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := call(child.ID, "board.read", `{}`); err != nil || got["html"] != "<p>x</p>" {
		t.Fatalf("child reads its root's board: %v %v", got, err)
	}
	for _, method := range []string{"board.write", "board.clear"} {
		if _, err := call(child.ID, method, `{"html":"<p>c</p>"}`); err == nil || !strings.Contains(err.Error(), "subagents may only read") {
			t.Fatalf("child %s: %v", method, err)
		}
	}

	if _, err = call(parent, "board.write", `{"scope":"global","title":"Directions","html":"<h1>g</h1>"}`); err != nil {
		t.Fatal(err)
	}
	global, _ := e.ReadBoard(ctx, "")
	if global.Scope != "global" || global.ConversationID != parent || global.Revision != 1 {
		t.Fatalf("global board %+v", global)
	}
	if _, err = call(parent, "board.clear", `{}`); err != nil {
		t.Fatal(err)
	}
	if board, _ = e.ReadBoard(ctx, parent); board.Revision != 4 || board.HTML != "" || string(board.State) != `{}` {
		t.Fatalf("clear %+v", board)
	}
	last := observed.events[len(observed.events)-1]
	if last.Kind != EventBoardChanged || last.ConversationID != parent || last.Status != "conversation" {
		t.Fatalf("event %+v", last)
	}
	var changed []Event
	for _, ev := range observed.events {
		if ev.Kind == EventBoardChanged {
			changed = append(changed, ev)
		}
	}
	if len(changed) != 5 || changed[3].ConversationID != "" {
		t.Fatalf("one board.changed per write, global with empty conversation: %+v", changed)
	}
}

func TestBoardWriteValidationAndSizeBound(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	big, _ := json.Marshal(map[string]string{"html": strings.Repeat("x", MaxBoardBytes+1)})
	for _, args := range []string{`{}`, `{"html":"a","template":"todo"}`, `{"template":"nope"}`, `{"html":"a","name":"Plan"}`, `{"html":"a","scope":"team"}`, `{"html":"a","extra":1}`, string(big)} {
		if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(args)); err == nil {
			t.Fatalf("accepted %.80s", args)
		}
	}
	if board, _ := e.ReadBoard(ctx, parent); board.Revision != 0 {
		t.Fatalf("rejected writes stored %+v", board)
	}
	if err := e.SetBoardState(ctx, parent, 0, json.RawMessage(`{}`)); err == nil {
		t.Fatal("state for a missing board accepted")
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"html":"a"}`)); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{`[]`, `null`, `{"a":"` + strings.Repeat("x", MaxBoardStateBytes) + `"}`} {
		if err := e.SetBoardState(ctx, parent, 1, json.RawMessage(state)); err == nil {
			t.Fatalf("state %.40s accepted", state)
		}
	}
}

func TestBoardActionFormatRevisionAndRateLimit(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	if _, _, _, err := e.BoardAction(ctx, parent, 0, "Submit", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("action on a missing board: %v", err)
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"scope":"global","title":"Open questions","template":"questionnaire","data":{}}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.BoardAction(ctx, "", 2, "Submit", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardConflict) {
		t.Fatalf("other revision: %v", err)
	}
	target, text, release, err := e.BoardAction(ctx, "", 1, " Submit\n [answers] ]x\u0007", json.RawMessage(`{"answers": {"q1": "yes"}}`))
	want := "[board action: Submit answers x] (global board \"Open questions\", revision 1)\n{\"answers\":{\"q1\":\"yes\"}}"
	if err != nil || target != parent || text != want {
		t.Fatalf("got %q %q %v", target, text, err)
	}
	if _, _, _, err = e.BoardAction(ctx, "", 1, "Again", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardRateLimited) {
		t.Fatalf("second action within a second: %v", err)
	}
	release()
	if _, _, _, err = e.BoardAction(ctx, "", 1, "Again", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("a released slot (input not admitted) does not count: %v", err)
	}
	// Ten admitted actions in the last minute exhaust the burst even when spaced by a second.
	key := boardKey("")
	e.boardActed[key] = nil
	for i := 0; i < boardActionBurst; i++ {
		e.boardActed[key] = append(e.boardActed[key], time.Now().Add(-time.Duration(50-i*2)*time.Second))
	}
	if _, _, _, err = e.BoardAction(ctx, "", 1, "Burst", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardRateLimited) {
		t.Fatalf("burst: %v", err)
	}
	e.boardActed[key] = e.boardActed[key][1:]
	if _, _, _, err = e.BoardAction(ctx, "", 1, "Burst", json.RawMessage(`{}`)); err != nil {
		t.Fatalf("below the burst: %v", err)
	}
	for _, label := range []string{"", "[]", strings.Repeat("l", 201)} {
		e.boardActed = nil
		if _, _, _, err = e.BoardAction(ctx, "", 1, label, json.RawMessage(`{}`)); !errors.Is(err, ErrBoardInvalid) {
			t.Fatalf("label %q: %v", label, err)
		}
	}
	big, _ := json.Marshal(strings.Repeat("x", MaxBoardActionBytes))
	if _, _, _, err = e.BoardAction(ctx, "", 1, "Big", big); !errors.Is(err, ErrBoardInvalid) {
		t.Fatalf("payload over the input bound: %v", err)
	}
	if _, err = e.capability(ctx, parent, "board.clear", json.RawMessage(`{"scope":"global"}`)); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err = e.BoardAction(ctx, "", 2, "After clear", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("cleared board: %v", err)
	}
	if err = e.SetBoardState(ctx, "", 2, json.RawMessage(`{}`)); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("state on a cleared board: %v", err)
	}
}

func TestBoardTemplatesAcceptedAndDescribed(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	raw, err := e.capability(ctx, parent, "board.templates", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var shapes string
	if err := json.Unmarshal(raw, &shapes); err != nil {
		t.Fatal(err)
	}
	write := capabilityCatalog["board.write"]
	for name := range boardTemplates {
		if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"template":"`+name+`","data":{}}`)); err != nil {
			t.Fatalf("template %s: %v", name, err)
		}
		if !strings.Contains(shapes, " "+name+" {") {
			t.Fatalf("board.templates lacks the shape of %s", name)
		}
		if !strings.Contains(write.Description, name) || !strings.Contains(write.Arguments["template"], name) {
			t.Fatalf("board.write does not name %s", name)
		}
	}
	for _, recipe := range []string{"todo for checklists", "actions for a yes/no confirmation", "options for choosing a direction", "questionnaire for several open questions"} {
		if !strings.Contains(write.Description, recipe) {
			t.Fatalf("board.write lacks the recipe %q", recipe)
		}
	}
}

func TestBoardWriteOfActionsOrOptionsResetsTheChoice(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	for revision, template := range []string{"actions", "options"} {
		if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"template":"`+template+`","data":{}}`)); err != nil {
			t.Fatal(err)
		}
		if err := e.SetBoardState(ctx, parent, int64(revision+1), json.RawMessage(`{"choice":"yes","note":"n"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"template":"options","data":{}}`)); err != nil {
		t.Fatal(err)
	}
	if board, _ := e.ReadBoard(ctx, parent); string(board.State) != `{}` {
		t.Fatalf("a new options board kept %s", board.State)
	}
	if err := e.SetBoardState(ctx, parent, 3, json.RawMessage(`{"done":{"a":true}}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"template":"todo","data":{}}`)); err != nil {
		t.Fatal(err)
	}
	if board, _ := e.ReadBoard(ctx, parent); string(board.State) != `{"done":{"a":true}}` {
		t.Fatalf("other templates keep the state: %s", board.State)
	}
}

func TestBoardReadKeepsMarkupUnescaped(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"html":"<b>a&b</b>"}`)); err != nil {
		t.Fatal(err)
	}
	raw, err := e.capability(ctx, parent, "board.read", json.RawMessage(`{}`))
	if err != nil || !strings.Contains(string(raw), `"html":"<b>a&b</b>"`) {
		t.Fatalf("%s %v", raw, err)
	}
}

// A markup-heavy document at the write bound reads back, with full published data
// and a full state, within the Python RPC bound of board.* calls.
func TestBoardAtTheBoundReadsBackWithinTheRPCBound(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	cell := "<b>&</b>"
	fill := func(n int) string { return strings.Repeat(cell, n/len(cell)) }
	raw, _ := marshalBoard(map[string]any{"html": fill(MaxBoardBytes - 64)}) // like Python's json.dumps: no HTML escaping
	if _, err := e.capability(ctx, parent, "board.write", raw); err != nil {
		t.Fatalf("write of %d bytes: %v", len(raw), err)
	}
	// Older versions stored published data HTML-escaped.
	old, _ := json.Marshal(boardPush{Revision: 1, Data: json.RawMessage(`"` + fill(boardsource.MaxOutput-64) + `"`)})
	if err := e.Store.PutState(ctx, boardKey(parent)+"/push", old); err != nil {
		t.Fatal(err)
	}
	if err := e.SetBoardState(ctx, parent, 1, []byte(`{"s":"`+fill(MaxBoardStateBytes-64)+`"}`)); err != nil {
		t.Fatal(err)
	}
	read, err := e.capability(ctx, parent, "board.read", json.RawMessage(`{}`))
	if err != nil || len(read) > kernel.MaxBoardHostBytes {
		t.Fatalf("read %d bytes (bound %d): %v", len(read), kernel.MaxBoardHostBytes, err)
	}
}

func TestPinBoardSurvivesReopen(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	e.Config.BoardHome = t.TempDir()
	observed := &boardEvents{}
	e.Observer = observed
	boardCall(t, e, parent, "board.write", `{"scope":"global","title":"Main","html":"<p>main</p>"}`)
	boardCall(t, e, parent, "board.write", `{"name":"ops","title":"Ops","html":"<p>ops</p>"}`)
	observed.events = nil

	if err := e.PinBoard(ctx, "global:ops", true); err != nil {
		t.Fatal(err)
	}
	if err := e.PinBoard(ctx, "", true); err != nil {
		t.Fatal(err)
	}
	if err := e.PinBoard(ctx, parent, true); !errors.Is(err, ErrBoardInvalid) {
		t.Fatalf("pin conversation board: %v", err)
	}
	if err := e.PinBoard(ctx, "global:missing", true); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("pin missing board: %v", err)
	}
	// Pinning emits snapshot.invalidate for boards, not board.changed (which marks unseen).
	for _, ev := range observed.events {
		if ev.Kind == EventBoardChanged {
			t.Fatalf("pin emitted board.changed: %+v", ev)
		}
	}
	boards, err := e.ListBoards(ctx)
	if err != nil || len(boards) != 2 {
		t.Fatalf("list %+v %v", boards, err)
	}
	pinOf := map[string]int64{}
	for _, b := range boards {
		pinOf[b.Scope] = b.Pinned
		if b.UpdatedAt == "" {
			t.Fatalf("missing updated_at on %+v", b)
		}
	}
	if pinOf["global:ops"] != 1 || pinOf["global"] != 2 {
		t.Fatalf("pin order %v", pinOf)
	}
	// Reopen with a fresh Engine on the same store (simulates daemon restart).
	e2 := &Engine{Store: e.Store, Config: e.Config}
	boards2, err := e2.ListBoards(ctx)
	if err != nil || len(boards2) != 2 {
		t.Fatalf("after restart: %+v %v", boards2, err)
	}
	pinOf2 := map[string]int64{}
	for _, b := range boards2 {
		pinOf2[b.Scope] = b.Pinned
	}
	if pinOf2["global:ops"] != 1 || pinOf2["global"] != 2 {
		t.Fatalf("pins after restart: %v", pinOf2)
	}
	if err := e2.PinBoard(ctx, "global:ops", false); err != nil {
		t.Fatal(err)
	}
	boards3, err := e2.ListBoards(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boards3 {
		if b.Scope == "global:ops" && b.Pinned != 0 {
			t.Fatalf("still pinned after unpin: %+v", b)
		}
		if b.Scope == "global" && b.Pinned != 1 {
			t.Fatalf("remaining pin order: %+v", b)
		}
	}
}

func TestDamagedBoardPinsStillListAndOneNewPinReplacesThem(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	e.Config.BoardHome = t.TempDir()
	boardCall(t, e, parent, "board.write", `{"scope":"global","title":"Main","html":"<p>main</p>"}`)
	boardCall(t, e, parent, "board.write", `{"name":"ops","title":"Ops","html":"<p>ops</p>"}`)
	corrupt := json.RawMessage(`{"wrong":"shape"}`)
	if err := e.Store.PutState(ctx, boardPinsKey, corrupt); err != nil {
		t.Fatal(err)
	}
	boards, err := e.ListBoards(ctx)
	if err != nil || len(boards) != 2 {
		t.Fatalf("unreadable pins hid boards: %+v %v", boards, err)
	}
	for _, b := range boards {
		if b.Pinned != 0 {
			t.Fatalf("expected unpinned on unreadable pins: %+v", b)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := e.PinBoard(cancelled, "global:ops", true); err == nil {
		t.Fatal("a pin without a read of the record succeeded")
	}
	if raw, err := e.Store.GetState(ctx, boardPinsKey); err != nil || string(raw) != string(corrupt) {
		t.Fatalf("the record was replaced without being read: %q %v", raw, err)
	}
	if err := e.PinBoard(ctx, "global:ops", true); err != nil {
		t.Fatal(err)
	}
	if pins, err := e.boardPins(ctx); err != nil || len(pins) != 1 || pins[0] != "global:ops" {
		t.Fatalf("pins %v %v", pins, err)
	}
}

func TestBoardSummaryUsesPublishUpdatedAt(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	e.Config.BoardHome = t.TempDir()
	boardCall(t, e, parent, "board.write", `{"name":"feed","title":"Feed","html":"<p>{{count}}</p>"}`)
	before, err := e.ListBoards(ctx)
	if err != nil || len(before) != 1 || before[0].UpdatedAt == "" {
		t.Fatalf("before publish: %+v %v", before, err)
	}
	time.Sleep(5 * time.Millisecond)
	boardCall(t, e, parent, "board.publish", `{"name":"feed","data":{"count":42}}`)
	after, err := e.ListBoards(ctx)
	if err != nil || len(after) != 1 {
		t.Fatalf("after publish: %+v %v", after, err)
	}
	tBefore, err1 := time.Parse(time.RFC3339Nano, before[0].UpdatedAt)
	tAfter, err2 := time.Parse(time.RFC3339Nano, after[0].UpdatedAt)
	if err1 != nil || err2 != nil || !tAfter.After(tBefore) {
		t.Fatalf("expected publish updated_at > write updated_at: before=%q after=%q (%v %v)", before[0].UpdatedAt, after[0].UpdatedAt, err1, err2)
	}
}

func TestSetBoardStateEmitsEventOnlyWhenChangedAndUnreadablePinsReplaced(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	observed := &boardEvents{}
	e.Observer = observed
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"scope":"global","title":"G","html":"<p>g</p>"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"scope":"conversation","title":"C","html":"<p>c</p>"}`)); err != nil {
		t.Fatal(err)
	}
	observed.events = nil

	if err := e.SetBoardState(ctx, "", 1, json.RawMessage(`{"a":1,"b":2}`)); err != nil {
		t.Fatal(err)
	}
	if len(observed.events) != 1 || observed.events[0].Kind != EventBoardState || observed.events[0].ConversationID != "" || observed.events[0].Status != BoardScopeGlobal {
		t.Fatalf("unexpected global board.state event: %+v", observed.events)
	}
	if err := e.SetBoardState(ctx, "", 1, json.RawMessage(`{"b":2,"a":1}`)); err != nil {
		t.Fatal(err)
	}
	if len(observed.events) != 1 {
		t.Fatalf("equal state should not emit event, got %d events", len(observed.events))
	}
	if err := e.SetBoardState(ctx, parent, 1, json.RawMessage(`{"x":true}`)); err != nil {
		t.Fatal(err)
	}
	if len(observed.events) != 2 || observed.events[1].Kind != EventBoardState || observed.events[1].ConversationID != parent || observed.events[1].Status != "conversation" {
		t.Fatalf("unexpected conversation board.state event: %+v", observed.events)
	}

	if err := e.Store.PutState(ctx, boardPinsKey, []byte(`{"pins":123}`)); err != nil {
		t.Fatal(err)
	}
	if err := e.PinBoard(ctx, "", true); err != nil {
		t.Fatalf("PinBoard should replace unreadable pins record: %v", err)
	}
	list, err := e.ListBoards(ctx)
	if err != nil || len(list) != 1 || list[0].Pinned != 1 {
		t.Fatalf("expected pinned board after recovery, got %+v err=%v", list, err)
	}
}
