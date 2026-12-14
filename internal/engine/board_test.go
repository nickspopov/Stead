package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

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
	if n := len(observed.events); n != 5 || observed.events[3].ConversationID != "" {
		t.Fatalf("one board.changed per write, global with empty conversation: %+v", observed.events)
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

// Markup-heavy template data at the write bound reads back, with a full state,
// within the Python RPC bound of board.* calls.
func TestBoardAtTheBoundReadsBackWithinTheRPCBound(t *testing.T) {
	ctx := context.Background()
	e, _, parent := roleEngine(t)
	cell := "<b>&</b>"
	rows := make([][]string, 0)
	args := func() []byte {
		raw, _ := marshalBoard(map[string]any{"template": "table", "data": map[string]any{"columns": []string{"a"}, "rows": rows}}) // like Python's json.dumps: no HTML escaping
		return raw
	}
	row := []string{strings.Repeat(cell, 64)}
	for n := (MaxBoardBytes - 4096) / (len(cell)*64 + 5); len(rows) < n; {
		rows = append(rows, row)
	}
	raw := args()
	if _, err := e.capability(ctx, parent, "board.write", raw); err != nil {
		t.Fatalf("write of %d bytes: %v", len(raw), err)
	}
	state := []byte(`{"s":"` + strings.Repeat(cell, (MaxBoardStateBytes-64)/len(cell)) + `"}`)
	if err := e.SetBoardState(ctx, parent, 1, state); err != nil {
		t.Fatal(err)
	}
	read, err := e.capability(ctx, parent, "board.read", json.RawMessage(`{}`))
	if err != nil || len(read) > kernel.MaxBoardHostBytes {
		t.Fatalf("read %d bytes (bound %d): %v", len(read), kernel.MaxBoardHostBytes, err)
	}
	if strings.Contains(string(read), `\u003c`) {
		t.Fatal("stored template data was HTML-escaped")
	}
}
