package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func boardProjectEngine(t *testing.T) (*Engine, string, *boardEvents) {
	t.Helper()
	e, _, parent := roleEngine(t)
	e.Config.BoardHome = t.TempDir()
	observed := &boardEvents{}
	e.Observer = observed
	return e, parent, observed
}

func boardCall(t *testing.T, e *Engine, id, method, args string) map[string]any {
	t.Helper()
	raw, err := e.capability(context.Background(), id, method, json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s %s: %v", method, args, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s: %s", method, raw)
	}
	return out
}

func TestNamedBoardProjectWriteListClear(t *testing.T) {
	ctx := context.Background()
	e, parent, observed := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"scope":"global","title":"Old","html":"<p>g</p>"}`)
	got := boardCall(t, e, parent, "board.write", `{"name":"plan","title":"Plan","html":"<p>a</p>","data":{"n":1}}`)
	if got["scope"] != "global:plan" || got["revision"].(float64) != 1 {
		t.Fatalf("write %v", got)
	}
	if last := observed.events[len(observed.events)-1]; last.Status != "global:plan" || last.ConversationID != "" {
		t.Fatalf("event %+v", last)
	}
	dir := filepath.Join(e.Config.BoardHome, "boards", "plan")
	if html, err := os.ReadFile(filepath.Join(dir, "index.html")); err != nil || string(html) != "<p>a</p>" {
		t.Fatalf("index.html %q %v", html, err)
	}
	if err := e.SetBoardState(ctx, "global:plan", 1, json.RawMessage(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	board := boardCall(t, e, parent, "board.read", `{"name":"plan"}`)
	if board["name"] != "plan" || board["html"] != "<p>a</p>" || board["conversation_id"] != parent || board["state"].(map[string]any)["x"] != 1.0 {
		t.Fatalf("read %v", board)
	}
	if unnamed, _ := e.ReadBoard(ctx, ""); unnamed.Title != "Old" || unnamed.Revision != 1 {
		t.Fatalf("named write touched the unnamed global board: %+v", unnamed)
	}
	boards, err := e.ListBoards(ctx)
	if err != nil || len(boards) != 2 || boards[0] != (BoardSummary{Scope: "global", Title: "Old", ConversationID: parent, Revision: 1}) || boards[1] != (BoardSummary{Scope: "global:plan", Name: "plan", Title: "Plan", ConversationID: parent, Revision: 1}) {
		t.Fatalf("list %+v %v", boards, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	boardCall(t, e, parent, "board.clear", `{"name":"plan"}`)
	if _, err := os.Stat(filepath.Join(dir, "index.html")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clear kept index.html: %v", err)
	}
	if notes, err := os.ReadFile(filepath.Join(dir, "notes.md")); err != nil || string(notes) != "mine" {
		t.Fatalf("clear touched other files: %q %v", notes, err)
	}
	if board, _ := e.ReadBoard(ctx, "global:plan"); board.Revision != 2 || boardHasContent(board) || string(board.State) != `{}` {
		t.Fatalf("cleared %+v", board)
	}
	if boards, _ = e.ListBoards(ctx); len(boards) != 1 {
		t.Fatalf("cleared board listed: %+v", boards)
	}
}

func TestNamedBoardKeepsActionOwnerUntilRebind(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"name":"plan","html":"<p>a</p>"}`)
	boardCall(t, e, "other", "board.write", `{"name":"plan","html":"<p>b</p>"}`)
	if target, _, _, err := e.BoardAction(ctx, "global:plan", 2, "Go", json.RawMessage(`{}`)); err != nil || target != parent {
		t.Fatalf("rewrite moved the owner: %q %v", target, err)
	}
	boardCall(t, e, "other", "board.write", `{"name":"plan","html":"<p>c</p>","rebind":true}`)
	if board, _ := e.ReadBoard(ctx, "global:plan"); board.ConversationID != "other" {
		t.Fatalf("rebind kept %q", board.ConversationID)
	}
}

func TestNamedBoardFileEditIsANewRevision(t *testing.T) {
	ctx := context.Background()
	e, parent, observed := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"name":"plan","html":"<p>a</p>","sources":{"b":{"python":"print(2)"},"a":{"python":"print(1)"}}}`)
	boardCall(t, e, parent, "board.write", `{"name":"data","template":"table","data":{"columns":["x"],"rows":[[1]]}}`)
	for range 2 {
		for _, key := range []string{"global:plan", "global:data"} {
			if board, err := e.ReadBoard(ctx, key); err != nil || board.Revision != 1 {
				t.Fatalf("unedited %s changed revision: %+v %v", key, board, err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(e.Config.BoardHome, "boards", "plan", "index.html"), []byte("<p>edited</p>"), 0o600); err != nil {
		t.Fatal(err)
	}
	events := len(observed.events)
	if _, _, _, err := e.BoardAction(ctx, "global:plan", 1, "Go", json.RawMessage(`{}`)); !errors.Is(err, ErrBoardConflict) {
		t.Fatalf("action on the replaced content: %v", err)
	}
	board, err := e.ReadBoard(ctx, "global:plan")
	if err != nil || board.Revision != 2 || board.HTML != "<p>edited</p>" || len(observed.events) != events+1 {
		t.Fatalf("edit %+v %v %d", board, err, len(observed.events)-events)
	}
	if err := e.SetBoardState(ctx, "global:plan", 2, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}
	project := filepath.Join(e.Config.BoardHome, "boards", "plan", "board.json")
	before, _ := os.ReadFile(project)
	if err := os.WriteFile(project, []byte(`{"title":"edited","template":"todo"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	board, err = e.ReadBoard(ctx, "global:plan")
	if err != nil || board.Revision != 3 || board.Title != "edited" || board.ConversationID != parent || board.Live {
		t.Fatalf("replaced board.json must not reuse a revision or lose the owner: %+v %v", board, err)
	}
	if after, _ := os.ReadFile(project); string(after) != `{"title":"edited","template":"todo"}` || string(before) == string(after) {
		t.Fatalf("read rewrote board.json: %s", after)
	}
}

func TestNamedBoardOversizedWriteKeepsTheProject(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"name":"a","html":"<p>a</p>"}`)
	rows := strings.Repeat("[1],", 60000) + "[1]"
	args := `{"name":"a","template":"table","data":{"columns":["n"],"rows":[` + rows + `]}}`
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(args)); err != nil {
		t.Fatalf("a table within the bound: %v", err)
	}
	if board, err := e.ReadBoard(ctx, "global:a"); err != nil || board.Revision != 2 || board.Template != "table" {
		t.Fatalf("read after a large write: %+v %v", board, err)
	}
	if err := os.WriteFile(filepath.Join(e.Config.BoardHome, "boards", "a", "board.json"), make([]byte, MaxBoardBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadBoard(ctx, "global:a"); !errors.Is(err, ErrBoardInvalid) {
		t.Fatalf("oversized board.json read: %v", err)
	}
	boardCall(t, e, parent, "board.clear", `{"name":"a"}`)
	if board, err := e.ReadBoard(ctx, "global:a"); err != nil || board.Revision != 3 || boardHasContent(board) {
		t.Fatalf("clear must repair an unreadable project: %+v %v", board, err)
	}
}

func TestBoardListNameOrderAndOneSnapshotWithSources(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	for _, name := range []string{"zeta", "alpha", "mid"} {
		boardCall(t, e, parent, "board.write", `{"name":"`+name+`","html":"<p>x</p>","source":{"python":"print(1)"}}`)
	}
	boards, err := e.ListBoards(ctx)
	if err != nil || len(boards) != 3 || boards[0].Name != "alpha" || boards[1].Name != "mid" || boards[2].Name != "zeta" {
		t.Fatalf("list %+v %v", boards, err)
	}
	e.boardMu.Lock()
	defer e.boardMu.Unlock()
	board, sources, err := e.currentBoardWithSources(ctx, "global:mid", 1)
	if err != nil || !board.Live || !strings.Contains(string(sources), "print(1)") {
		t.Fatalf("snapshot %+v %s %v", board, sources, err)
	}
	if _, sources, err = e.currentBoardWithSources(ctx, "global:mid", 2); !errors.Is(err, ErrBoardConflict) || sources != nil {
		t.Fatalf("stale revision %s %v", sources, err)
	}
}

func TestNamedBoardRejectsMalformedSubscriptions(t *testing.T) {
	e, parent, _ := boardProjectEngine(t)
	ctx := t.Context()
	boardCall(t, e, parent, "board.write", `{"name":"live","html":"preview"}`)
	for _, raw := range []string{`{"sources":"x"}`, `{"sources":{"bad/key":{"python":"print(1)"}}}`} {
		if err := os.WriteFile(filepath.Join(e.Config.BoardHome, "boards", "live", "board.json"), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		b, err := e.ReadBoard(ctx, "global:live")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = e.BoardData(ctx, b.Scope, b.Revision, false); !errors.Is(err, ErrBoardInvalid) {
			t.Fatalf("%s: %v", raw, err)
		}
	}
}

func TestNamedBoardRejectsBadNamesEscapesAndOversizedFiles(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	for _, key := range []string{"global:", "global:Plan", "global:-x", "global:a/b", "global:" + strings.Repeat("a", 65)} {
		if _, err := e.ReadBoard(ctx, key); !errors.Is(err, ErrBoardInvalid) {
			t.Fatalf("%q: %v", key, err)
		}
	}
	for _, args := range []string{`{"name":"../x","html":"a"}`, `{"name":"x","scope":"conversation","html":"a"}`} {
		if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(args)); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "board.json"), []byte(`{"revision":1,"title":"stolen"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	boards := filepath.Join(e.Config.BoardHome, "boards")
	if err := os.MkdirAll(filepath.Join(boards, "big"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(boards, "evil")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadBoard(ctx, "global:evil"); err == nil {
		t.Fatal("read through a symlink out of the agent home")
	}
	if _, err := e.capability(ctx, parent, "board.write", json.RawMessage(`{"name":"evil","html":"a"}`)); err == nil {
		t.Fatal("wrote through a symlink out of the agent home")
	}
	if err := os.WriteFile(filepath.Join(boards, "big", "board.json"), []byte(`{"revision":1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boards, "big", "index.html"), make([]byte, MaxBoardBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.ReadBoard(ctx, "global:big"); !errors.Is(err, ErrBoardInvalid) {
		t.Fatalf("oversized board: %v", err)
	}
	if list, err := e.ListBoards(ctx); err != nil || len(list) != 0 {
		t.Fatalf("unreadable boards must not break the list: %+v %v", list, err)
	}
}

func TestListBoardsLeavesOutAnUnreadableAccessRow(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"name":"broken","html":"<p>a</p>"}`)
	boardCall(t, e, parent, "board.write", `{"name":"plan","html":"<p>b</p>"}`)
	if err := e.Store.PutState(ctx, boardKey("global:broken")+"/files", json.RawMessage(`{"grant":5}`)); err != nil {
		t.Fatal(err)
	}
	if list, err := e.ListBoards(ctx); err != nil || len(list) != 1 || list[0].Name != "plan" {
		t.Fatalf("list %+v %v", list, err)
	}
	if _, err := e.ReadBoard(ctx, "global:broken"); !errors.Is(err, errBoardAccessUnreadable) {
		t.Fatalf("read hides the unreadable row: %v", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.ListBoards(cancelled); err == nil {
		t.Fatal("a failed store read gave a list")
	}
}

func TestBoardSourcesStayOffTheBoard(t *testing.T) {
	ctx := context.Background()
	e, parent, _ := boardProjectEngine(t)
	boardCall(t, e, parent, "board.write", `{"html":"<p>{{ $ }}</p>","source":{"python":"print(1)"}}`)
	boardCall(t, e, parent, "board.write", `{"name":"live","html":"<p>{{ a }}</p>","sources":{"a":{"python":"print(1)"}}}`)
	for _, key := range []string{parent, "global:live"} {
		raw, err := e.capability(ctx, parent, "board.read", json.RawMessage(map[string]string{parent: `{}`, "global:live": `{"name":"live"}`}[key]))
		if err != nil || !strings.Contains(string(raw), `"live":true`) || strings.Contains(string(raw), "print") {
			t.Fatalf("%s read %s %v", key, raw, err)
		}
		e.boardMu.Lock()
		_, sources, err := e.readBoardWithSources(ctx, key)
		e.boardMu.Unlock()
		if err != nil || !strings.Contains(string(sources), "print(1)") {
			t.Fatalf("%s sources %s %v", key, sources, err)
		}
	}
	boardCall(t, e, parent, "board.clear", `{}`)
	e.boardMu.Lock()
	_, sources, err := e.readBoardWithSources(ctx, parent)
	e.boardMu.Unlock()
	if err != nil || sources != nil {
		t.Fatalf("clear kept sources %s %v", sources, err)
	}
}
