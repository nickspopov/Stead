package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/slack"
)

func historyHas(t *testing.T, d *daemon, conv, want string) {
	t.Helper()
	quoted, _ := json.Marshal(want)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		page, err := d.client.History(context.Background(), conv, 0, 20)
		if err != nil {
			t.Fatal(err)
		}
		rows, _ := json.Marshal(page.Rows)
		if strings.Contains(string(rows), strings.Trim(string(quoted), `"`)) {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%q missing from history: %s", want, rows)
		}
	}
}

func TestBoardRoutesStateActionAndEvent(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "board-1", "")
	if b, err := d.client.Board(ctx, conv); err != nil || b.Revision != 0 || b.Scope != "conversation" {
		t.Fatalf("empty board %+v %v", b, err)
	}
	if _, err := d.client.Board(ctx, "missing"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("unknown conversation: %v", err)
	}
	if err := d.client.SetBoardState(ctx, conv, 0, json.RawMessage(`{"a":1}`)); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("state before write: %v", err)
	}
	updates := d.client.Subscribe(ctx, conv)
	awaitConnected(t, updates)
	if _, err := d.host.Engine.BoardCall(ctx, conv, "board.write", json.RawMessage(`{"title":"Questions","template":"questionnaire","data":{"topics":[]}}`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for seen := false; !seen; {
		select {
		case u := <-updates:
			if u.Event != nil && u.Event.Kind == localapi.EventBoardChanged {
				var p localapi.BoardPayload
				seen = json.Unmarshal(u.Event.Payload, &p) == nil && p.Scope == "conversation" && u.Event.ConversationID == conv
			}
		case <-deadline:
			t.Fatal("no board.changed event")
		}
	}
	if err := d.client.SetBoardState(ctx, conv, 1, json.RawMessage(`{"answers":{"q1":"b"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := d.client.SetBoardState(ctx, conv, 1, json.RawMessage(`[1]`)); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("array state: %v", err)
	}
	if err := d.client.SetBoardState(ctx, conv, 7, json.RawMessage(`{}`)); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("state for another revision: %v", err)
	}
	full, _ := json.Marshal(map[string]string{"a": strings.Repeat("x", engine.MaxBoardStateBytes-16)})
	if err := d.client.SetBoardState(ctx, conv, 1, full); err != nil {
		t.Fatalf("state at the advertised bound must pass the body limit: %v", err)
	}
	if err := d.client.SetBoardState(ctx, conv, 1, json.RawMessage(`{"answers":{"q1":"b"}}`)); err != nil {
		t.Fatal(err)
	}
	b, err := d.client.Board(ctx, conv)
	if err != nil || b.Revision != 1 || b.Template != "questionnaire" || string(b.State) != `{"answers":{"q1":"b"}}` {
		t.Fatalf("board %+v %v", b, err)
	}

	if _, err = d.client.BoardAction(ctx, conv, localapi.BoardActionRequest{RequestID: "board-act-0", Revision: 2, Label: "Submit", Payload: json.RawMessage(`{}`)}); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("stale revision: %v", err)
	}
	big, _ := json.Marshal(map[string]string{"a": strings.Repeat("x", engine.MaxBoardActionBytes)})
	if _, err = d.client.BoardAction(ctx, conv, localapi.BoardActionRequest{RequestID: "board-act-big", Revision: 1, Label: "Submit", Payload: big}); err == nil {
		t.Fatal("payload over the input bound accepted")
	}
	receipt, err := d.client.BoardAction(ctx, conv, localapi.BoardActionRequest{RequestID: "board-act-1", Revision: 1, Label: "Submit [answers]", Payload: json.RawMessage(`{"answers":{"q1":"b"}}`)})
	if err != nil || receipt.ConversationID != conv || receipt.WorkID == "" {
		t.Fatalf("action %+v %v", receipt, err)
	}
	if _, err = d.client.BoardAction(ctx, conv, localapi.BoardActionRequest{RequestID: "board-act-2", Revision: 1, Label: "Again", Payload: json.RawMessage(`{}`)}); apiCode(err) != localapi.CodeOverloaded {
		t.Fatalf("second action within a second: %v", err)
	}
	historyHas(t, d, conv, "[board action: Submit answers] (conversation board \"Questions\", revision 1)\n{\"answers\":{\"q1\":\"b\"}}")
	if status, _ := raw(t, d, http.MethodPost, "/v1/profiles/default/boards/global/action", `{"request_id":"g1","revision":0,"label":"x","payload":{}}`); status != http.StatusNotFound {
		t.Fatalf("action on an unwritten global board: %d", status)
	}
}

// The global board's actions go to the conversation that wrote the shown
// revision; a Slack-routed root conversation receives them too.
func TestBoardActionRoutesToTheWriterOfTheShownRevision(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	local := createLocal(t, d, "board-local", "")
	slackConversation, err := d.host.Engine.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.home, "slack.sqlite")
	s, err := slack.New(slack.Config{BotToken: "xoxb-test", AppToken: "xapp-test", OwnerUserID: "U1", WorkspaceID: "T1", DBPath: path}, d.host.Engine)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO routes(id,conversation,channel,thread) VALUES('r1',?,'D1','1.0')`, slackConversation); err != nil {
		t.Fatal(err)
	}
	write := func(conv, title string) {
		t.Helper()
		if _, err := d.host.Engine.BoardCall(ctx, conv, "board.write", json.RawMessage(`{"scope":"global","title":"`+title+`","html":"<p>x</p>"}`)); err != nil {
			t.Fatal(err)
		}
	}
	write(local, "A")
	write(slackConversation, "B")
	if _, err := d.client.BoardAction(ctx, localapi.BoardGlobal, localapi.BoardActionRequest{RequestID: "g-stale", Revision: 1, Label: "Answer A", Payload: json.RawMessage(`{}`)}); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("answer to revision A after B rewrote the board: %v", err)
	}
	receipt, err := d.client.BoardAction(ctx, localapi.BoardGlobal, localapi.BoardActionRequest{RequestID: "g-slack", Revision: 2, Label: "Answer B", Payload: json.RawMessage(`{"ok":true}`)})
	if err != nil || receipt.ConversationID != slackConversation {
		t.Fatalf("Slack-routed writer must receive the action: %+v %v", receipt, err)
	}
	historyHas(t, d, slackConversation, `[board action: Answer B] (global board "B", revision 2)`)
	// The action is local input: its answer is never queued for Slack.
	tasksDB, err := sql.Open("sqlite", filepath.Join(d.home, "tasks.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer tasksDB.Close()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var status, destination, delivery string
		if err = tasksDB.QueryRow(`SELECT status,destination,delivery_status FROM work WHERE id=?`, receipt.WorkID).Scan(&status, &destination, &delivery); err != nil {
			t.Fatal(err)
		}
		if status == "completed" || status == "failed" {
			if destination != "" || delivery != "" {
				t.Fatalf("board action work destination %q delivery %q", destination, delivery)
			}
			break
		}
		if time.Now().After(end) {
			t.Fatalf("board action work status %s", status)
		}
	}
	if _, err = d.host.Engine.BoardCall(ctx, local, "board.clear", json.RawMessage(`{"scope":"global"}`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, err = d.client.BoardAction(ctx, localapi.BoardGlobal, localapi.BoardActionRequest{RequestID: "g-cleared", Revision: 3, Label: "x", Payload: json.RawMessage(`{}`)}); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("cleared board: %v", err)
	}
}

// A named global board is listed, read, given data and announced as a global
// board: its event reaches a conversation's stream without a conversation ID.
func TestNamedGlobalBoardListDataAndEvent(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "board-named", "")
	updates := d.client.Subscribe(ctx, conv)
	awaitConnected(t, updates)
	if _, err := d.host.Engine.BoardCall(ctx, conv, "board.write", json.RawMessage(`{"scope":"global","name":"notes","title":"Notes","html":"<p>x</p>"}`)); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(5 * time.Second)
	for seen := false; !seen; {
		select {
		case u := <-updates:
			if u.Event != nil && u.Event.Kind == localapi.EventBoardChanged {
				var p localapi.BoardPayload
				if json.Unmarshal(u.Event.Payload, &p) != nil || p.Scope != "global:notes" || u.Event.ConversationID != "" {
					t.Fatalf("board.changed %+v %s", u.Event, u.Event.Payload)
				}
				seen = true
			}
		case <-deadline:
			t.Fatal("no board.changed event")
		}
	}
	boards, err := d.client.Boards(ctx)
	want := []localapi.BoardSummary{{Scope: "global:notes", Name: "notes", Title: "Notes", ConversationID: conv, Revision: 1}}
	if err != nil || !reflect.DeepEqual(boards, want) {
		t.Fatalf("boards %+v %v", boards, err)
	}
	if b, err := d.client.Board(ctx, "global:notes"); err != nil || b.Name != "notes" || b.HTML != "<p>x</p>" || b.Revision != 1 {
		t.Fatalf("board %+v %v", b, err)
	}
	if err = d.client.SetBoardState(ctx, "global:notes", 1, json.RawMessage(`{"a":1}`)); err != nil {
		t.Fatal(err)
	}
	data, err := d.client.BoardData(ctx, "global:notes", 1, true)
	if err != nil || string(data) != `{"version":"","sources":{}}` {
		t.Fatalf("data %s %v", data, err)
	}
	if _, err = d.client.BoardData(ctx, "global:notes", 2, false); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("data of another revision: %v", err)
	}
	if _, err = d.client.Board(ctx, "global:Bad!"); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("invalid name: %v", err)
	}
	if _, err = d.client.BoardData(ctx, "missing", 1, false); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("unknown conversation: %v", err)
	}
	for _, query := range []string{"", "?revision=0", "?revision=x", "?revision=1&force=maybe"} {
		if status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/boards/global:notes/data"+query, ""); status != http.StatusBadRequest {
			t.Fatalf("query %q: %d %s", query, status, body)
		}
	}
}

// The owner's answer and the file calls of a board pass the local API with
// their stable codes; a file of the largest size fits both ways.
func TestBoardFilesThroughTheLocalAPI(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "board-files", "")
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent := func(method string, args map[string]any) {
		t.Helper()
		raw, _ := json.Marshal(args)
		if _, err := d.host.Engine.BoardCall(ctx, conv, method, raw); err != nil {
			t.Fatal(err)
		}
	}
	access := func() (files struct {
		Request, Grant *struct{ ID, Folder, Mode, Reason string }
	}) {
		t.Helper()
		board, err := d.client.Board(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		if board.Files != nil {
			if err = json.Unmarshal(board.Files, &files); err != nil {
				t.Fatal(err)
			}
		}
		return files
	}
	agent("board.write", map[string]any{"html": "<p>x</p>"})
	if access().Request != nil {
		t.Fatal("a new board has a request")
	}
	agent("board.request_files", map[string]any{"folder": folder, "mode": "read-write", "reason": "Edit"})
	request := access().Request
	if request == nil || request.Folder != folder || request.Reason != "Edit" {
		t.Fatalf("%+v", request)
	}
	answer := func(id, action string) error {
		return d.client.AnswerBoardAccess(ctx, conv, localapi.BoardAccessRequest{ID: id, Action: action})
	}
	if err := answer("other", "allow"); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("another id: %v", err)
	}
	if err := answer(request.ID, "grant"); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("unknown action: %v", err)
	}
	if err := answer(request.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	grant := access().Grant
	call := func(revision int64, op string, args map[string]any, out any) string {
		t.Helper()
		raw, _ := json.Marshal(args)
		reply, err := d.client.BoardFiles(ctx, conv, localapi.BoardFilesRequest{Revision: revision, Grant: grant.ID, Op: op, Args: raw})
		if err != nil {
			return apiCode(err)
		}
		if err = json.Unmarshal(reply, out); err != nil {
			t.Fatal(err)
		}
		return ""
	}
	text := strings.Repeat("\x01", boardfiles.MaxFileBytes) // six bytes each in JSON
	var saved boardfiles.Saved
	var file boardfiles.File
	if code := call(1, "create", map[string]any{"path": "big.md", "text": text}, &saved); code != "" {
		t.Fatal(code)
	}
	if code := call(1, "read", map[string]any{"path": "big.md"}, &file); code != "" || file.Text != text || file.Version != saved.Version {
		t.Fatalf("%q, %d bytes", code, len(file.Text))
	}
	for name, got := range map[string]string{
		boardfiles.Stale:    call(2, "read", map[string]any{"path": "big.md"}, nil),
		boardfiles.Invalid:  call(1, "read", map[string]any{"path": "../x"}, nil),
		boardfiles.NotFound: call(1, "read", map[string]any{"path": "x"}, nil),
		boardfiles.Conflict: call(1, "remove", map[string]any{"path": "big.md", "version": "old"}, nil),
		boardfiles.Exists:   call(1, "create", map[string]any{"path": "big.md"}, nil),
		boardfiles.TooLarge: call(1, "create", map[string]any{"path": "more.md", "text": text + "x"}, nil),
	} {
		if got != name {
			t.Errorf("want %s, got %q", name, got)
		}
	}
	if err := os.RemoveAll(folder); err != nil {
		t.Fatal(err)
	}
	if code := call(1, "list", map[string]any{}, nil); code != boardfiles.Unavailable {
		t.Errorf("missing folder: %q", code)
	}
	if err := answer(grant.ID, "revoke"); err != nil {
		t.Fatal(err)
	}
	if code := call(1, "list", map[string]any{}, nil); code != boardfiles.NoAccess {
		t.Errorf("after revoke: %q", code)
	}
}
