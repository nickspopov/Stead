package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/boardfiles"
)

type boardFilesTest struct {
	*testing.T
	e      *Engine
	parent string
	dir    string
}

func newBoardFilesTest(t *testing.T) *boardFilesTest {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", filepath.Join(base, "home"))
	e, _, parent := roleEngine(t)
	e.Config.BoardHome = filepath.Join(base, "home", "agent")
	dir := filepath.Join(base, "home", "notes")
	for _, d := range []string{e.Config.BoardHome, dir, dir + "2"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "a.md"), []byte(filepath.Base(d)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return &boardFilesTest{t, e, parent, dir}
}

func (t *boardFilesTest) agent(method string, args map[string]any) (map[string]any, error) {
	t.Helper()
	raw, _ := json.Marshal(args)
	reply, err := t.e.capability(context.Background(), t.parent, method, raw)
	out := map[string]any{}
	if err == nil {
		err = json.Unmarshal(reply, &out)
	}
	return out, err
}

func (t *boardFilesTest) must(method string, args map[string]any) map[string]any {
	t.Helper()
	out, err := t.agent(method, args)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (t *boardFilesTest) access(key string) (access boardAccess, revision int64) {
	t.Helper()
	board, err := t.e.ReadBoard(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if access, err = decodeBoardAccess(board.Files); err != nil {
		t.Fatal(err)
	}
	return access, board.Revision
}

// allow asks for dir on the board at key and lets the owner allow it.
func (t *boardFilesTest) allow(key, dir, mode string, target map[string]any) *boardFolder {
	t.Helper()
	args := map[string]any{"folder": dir, "mode": mode, "reason": "Edit notes"}
	for k, v := range target {
		args[k] = v
	}
	if got := t.must("board.request_files", args); got["status"] != "pending" {
		t.Fatalf("request %v", got)
	}
	access, _ := t.access(key)
	if err := t.e.AnswerBoardAccess(context.Background(), key, access.Request.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	access, _ = t.access(key)
	return access.Grant
}

// call returns the error code of a file call, "" for success.
func (t *boardFilesTest) call(key string, revision int64, grant, op, args string) (any, string) {
	t.Helper()
	out, err := t.e.BoardFiles(context.Background(), key, revision, grant, op, json.RawMessage(args))
	var refused *boardfiles.Error
	if errors.As(err, &refused) {
		return nil, refused.Code
	}
	if err != nil {
		t.Fatal(err)
	}
	return out, ""
}

func TestBoardFileAccessIsAskedByTheAgentAndGivenByTheOwner(tt *testing.T) {
	t := newBoardFilesTest(tt)
	ctx := context.Background()
	ask := map[string]any{"folder": t.dir, "mode": "read", "reason": "Show [notes]\nhere"}
	if _, err := t.agent("board.request_files", ask); !errors.Is(err, ErrBoardNotFound) {
		t.Fatalf("request before a board: %v", err)
	}
	t.must("board.write", map[string]any{"html": "<p>x</p>"})
	for name, bad := range map[string]map[string]any{
		"home": {"folder": filepath.Dir(t.dir), "reason": "x"}, "agent home": {"folder": t.e.Config.BoardHome, "reason": "x"},
		"no reason": {"folder": t.dir}, "mode": {"folder": t.dir, "reason": "x", "mode": "write"}, "grant": {"folder": t.dir, "reason": "x", "granted": true},
	} {
		if _, err := t.agent("board.request_files", bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if got := t.must("board.request_files", ask); got["status"] != "pending" {
		t.Fatal(got)
	}
	first, revision := t.access(t.parent)
	if r := first.Request; r == nil || first.Grant != nil || r.Folder != t.dir || r.Mode != "read" || r.Reason != "Show notes here" {
		t.Fatalf("%+v", first)
	}
	if _, code := t.call(t.parent, revision, first.Request.ID, "read", `{"path":"a.md"}`); code != boardfiles.NoAccess {
		t.Fatalf("a request already gives access: %q", code)
	}
	// Asking the same again keeps the question; another one replaces it, and the old answer then counts for nothing.
	t.must("board.request_files", ask)
	if again, _ := t.access(t.parent); again.Request.ID != first.Request.ID {
		t.Error("the same request changed its id")
	}
	ask["mode"] = "read-write"
	t.must("board.request_files", ask)
	if err := t.e.AnswerBoardAccess(ctx, t.parent, first.Request.ID, "allow"); !errors.Is(err, ErrBoardAccessChanged) {
		t.Fatalf("an answer to a replaced request: %v", err)
	}
	second, _ := t.access(t.parent)
	if err := t.e.AnswerBoardAccess(ctx, t.parent, second.Request.ID, "refuse"); err != nil {
		t.Fatal(err)
	}
	if refused, _ := t.access(t.parent); refused.Grant != nil || !refused.Request.Refused {
		t.Fatalf("%+v", refused)
	}
	if err := t.e.AnswerBoardAccess(ctx, t.parent, second.Request.ID, "allow"); !errors.Is(err, ErrBoardAccessChanged) {
		t.Fatalf("a refused request was allowed: %v", err)
	}

	observed := &boardEvents{}
	t.e.Observer = observed
	grant := t.allow(t.parent, t.dir, "read", nil)
	if n := len(observed.events); n != 2 || observed.events[1].Kind != EventBoardChanged || observed.events[1].ConversationID != t.parent {
		t.Errorf("events %+v", observed.events)
	}
	if got, code := t.call(t.parent, revision, grant.ID, "read", `{"path":"a.md"}`); code != "" || got.(boardfiles.File).Text != "notes" {
		t.Fatal(got, code)
	}
	if _, code := t.call(t.parent, revision, grant.ID, "create", `{"path":"b.md","text":"x"}`); code != boardfiles.ReadOnly {
		t.Errorf("create with read access: %q", code)
	}
	if got := t.must("board.request_files", map[string]any{"folder": t.dir, "reason": "x"}); got["status"] != "granted" {
		t.Errorf("covered request %v", got)
	}
	wider := t.allow(t.parent, t.dir, "read-write", nil)
	if wider.ID != grant.ID || wider.Mode != "read-write" {
		t.Errorf("a wider mode of the same folder: %+v", wider)
	}
	if _, code := t.call(t.parent, revision, grant.ID, "create", `{"path":"b.md","text":"x"}`); code != "" {
		t.Error(code)
	}
	other := t.allow(t.parent, t.dir+"2", "read-write", nil)
	if other.ID == grant.ID {
		t.Error("another folder kept the grant id")
	}
	if _, code := t.call(t.parent, revision, grant.ID, "create", `{"path":"c.md","text":"x"}`); code != boardfiles.NoAccess {
		t.Errorf("a document shown with the first folder used the second: %q", code)
	}
	if err := t.e.AnswerBoardAccess(ctx, t.parent, other.ID, "revoke"); err != nil {
		t.Fatal(err)
	}
	if _, code := t.call(t.parent, revision, other.ID, "read", `{"path":"a.md"}`); code != boardfiles.NoAccess {
		t.Errorf("after revoke: %q", code)
	}
}

func TestBoardFileGrantBelongsToOneBoardAndItsShownDocument(tt *testing.T) {
	t := newBoardFilesTest(tt)
	keys := map[string]map[string]any{t.parent: nil, "": {"scope": "global"}, "global:notes": {"name": "notes"}}
	write := func(target map[string]any, html string) {
		args := map[string]any{"html": html}
		for k, v := range target {
			args[k] = v
		}
		t.must("board.write", args)
	}
	for _, target := range keys {
		write(target, "<p>1</p>")
	}
	for key, target := range keys {
		grant := t.allow(key, t.dir, "read-write", target)
		_, revision := t.access(key)
		if _, code := t.call(key, revision, grant.ID, "read", `{"path":"a.md"}`); code != "" {
			t.Fatalf("%q: %s", key, code)
		}
		for other := range keys {
			_, otherRevision := t.access(other)
			if _, code := t.call(other, otherRevision, grant.ID, "read", `{"path":"a.md"}`); other != key && code != boardfiles.NoAccess {
				t.Errorf("the grant of %q works on %q: %q", key, other, code)
			}
		}
		write(target, "<p>2</p>")
		if _, code := t.call(key, revision, grant.ID, "create", `{"path":"stale.md","text":"x"}`); code != boardfiles.Stale {
			t.Errorf("%q: the document from before a rewrite wrote: %q", key, code)
		}
		if _, code := t.call(key, revision+1, grant.ID, "read", `{"path":"a.md"}`); code != "" {
			t.Errorf("%q: the grant did not survive a rewrite: %q", key, code)
		}
		clear := map[string]any{}
		for k, v := range target {
			clear[k] = v
		}
		t.must("board.clear", clear)
		write(target, "<p>3</p>")
		if access, _ := t.access(key); access.Grant != nil || access.Request != nil {
			t.Errorf("%q: access after clear %+v", key, access)
		}
	}
	// Deleting a named board's files ends the grant, whether or not anyone looked in between.
	target := keys["global:notes"]
	project := filepath.Join(t.e.Config.BoardHome, "boards", "notes")
	for _, look := range []bool{true, false} {
		t.allow("global:notes", t.dir, "read-write", target)
		if err := os.WriteFile(filepath.Join(project, "index.html"), []byte("<p>edited</p>"), 0o600); err != nil {
			t.Fatal(err)
		}
		if access, _ := t.access("global:notes"); access.Grant == nil {
			t.Error("editing the board's file ended the grant")
		}
		if err := os.RemoveAll(project); err != nil {
			t.Fatal(err)
		}
		if look {
			t.access("global:notes")
		}
		write(target, "<p>new</p>")
		if access, _ := t.access("global:notes"); access.Grant != nil {
			t.Errorf("a new board has the deleted one's grant (looked: %v)", look)
		}
	}
	// Another directory under the board's name is another board.
	t.allow("global:notes", t.dir, "read-write", target)
	if err := os.Rename(project, project+"-old"); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(project, os.DirFS(project+"-old")); err != nil {
		t.Fatal(err)
	}
	if access, _ := t.access("global:notes"); access.Grant != nil {
		t.Error("a board directory put in the place of another has its grant")
	}
	if err := errors.Join(os.RemoveAll(project), os.Rename(project+"-old", project)); err != nil {
		t.Fatal(err)
	}
	if access, _ := t.access("global:notes"); access.Grant != nil {
		t.Error("the grant came back with the earlier directory")
	}
	// Without its HTML the board shows nothing, and its access can still be revoked.
	grant := t.allow("global:notes", t.dir, "read-write", target)
	if err := os.Remove(filepath.Join(project, "index.html")); err != nil {
		t.Fatal(err)
	}
	if list, err := t.e.ListBoards(context.Background()); err != nil || len(list) != 2 || list[1].Name != "notes" {
		t.Errorf("a board without content but with access is not listed: %+v %v", list, err)
	}
	if err := os.WriteFile(filepath.Join(project, "board.json"), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := t.e.AnswerBoardAccess(context.Background(), "global:notes", grant.ID, "revoke"); err != nil {
		t.Errorf("revoke on a broken board: %v", err)
	}
	write(target, "<p>repaired</p>")
	if access, _ := t.access("global:notes"); access.Grant != nil {
		t.Error("access after revoke")
	}
	// A list, or a write, that meets another directory ends the access for good.
	for name, meet := range map[string]func(){
		"list":  func() { t.e.ListBoards(context.Background()) },
		"write": func() { write(target, "<p>other</p>") },
	} {
		t.allow("global:notes", t.dir, "read-write", target)
		if err := errors.Join(os.Rename(project, project+"-old"), os.CopyFS(project, os.DirFS(project+"-old"))); err != nil {
			t.Fatal(err)
		}
		meet()
		if err := errors.Join(os.RemoveAll(project), os.Rename(project+"-old", project)); err != nil {
			t.Fatal(err)
		}
		if access, _ := t.access("global:notes"); access.Grant != nil {
			t.Errorf("%s: the grant came back with the earlier directory", name)
		}
	}
	if _, err := os.Stat(filepath.Join(t.dir, "stale.md")); !os.IsNotExist(err) {
		t.Error("stale.md was written")
	}
}

func TestAFolderPutInThePlaceOfTheGrantedOneNeedsApproval(tt *testing.T) {
	t := newBoardFilesTest(tt)
	t.must("board.write", map[string]any{"html": "<p>x</p>"})
	ask := map[string]any{"folder": t.dir, "mode": "read-write", "reason": "Edit"}
	swap := func() {
		t.Helper()
		for _, move := range [][2]string{{t.dir, t.dir + "3"}, {t.dir + "2", t.dir}, {t.dir + "3", t.dir + "2"}} {
			if err := os.Rename(move[0], move[1]); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.must("board.request_files", ask)
	access, revision := t.access(t.parent)
	swap()
	if err := t.e.AnswerBoardAccess(context.Background(), t.parent, access.Request.ID, "allow"); !errors.Is(err, ErrBoardAccessChanged) {
		t.Errorf("the folder was replaced while the owner read: %v", err)
	}
	grant := t.allow(t.parent, t.dir, "read-write", nil)
	swap()
	if _, code := t.call(t.parent, revision, grant.ID, "read", `{"path":"a.md"}`); code != boardfiles.Unavailable {
		t.Errorf("read of the folder that replaced the granted one: %q", code)
	}
	if again := t.allow(t.parent, t.dir, "read-write", nil); again.ID == grant.ID {
		t.Error("the new folder kept the grant id")
	}
}

// A disk that hangs in a change stops neither the boards nor a revocation.
func TestAHangingChangeDoesNotHoldTheBoards(tt *testing.T) {
	t := newBoardFilesTest(tt)
	t.must("board.write", map[string]any{"html": "<p>x</p>"})
	grant := t.allow(t.parent, t.dir, "read-write", nil)
	hang := make(chan struct{})
	started := make(chan struct{})
	go t.e.changeBoardFiles(context.Background(), t.parent, func() error { return nil }, func() error { close(started); <-hang; return nil })
	<-started
	defer close(hang)
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := t.e.AnswerBoardAccess(short, t.parent, grant.ID, "revoke"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("revoke must wait for a change under way: %v", err)
	}
	if access, _ := t.access(t.parent); access.Grant != nil {
		t.Error("the grant is still there")
	}
	other, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := t.e.BoardCall(other, t.parent, "board.write", json.RawMessage(`{"name":"other","html":"<p>x</p>"}`)); err != nil {
		t.Errorf("another board waits for the change: %v", err)
	}
}

func TestNoBoardFileChangeFollowsARevocation(tt *testing.T) {
	t := newBoardFilesTest(tt)
	t.must("board.write", map[string]any{"html": "<p>x</p>"})
	_, revision := t.access(t.parent)
	for range 20 {
		grant := t.allow(t.parent, t.dir, "read-write", nil)
		t.e.boardFileRates = nil
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range 8 {
				raw, _ := json.Marshal(map[string]string{"path": string(rune('b'+i)) + ".md", "text": "x"})
				t.e.BoardFiles(context.Background(), t.parent, revision, grant.ID, "create", raw)
			}
		}()
		if err := t.e.AnswerBoardAccess(context.Background(), t.parent, grant.ID, "revoke"); err != nil {
			t.Fatal(err)
		}
		before, _ := os.ReadDir(t.dir)
		<-done
		after, _ := os.ReadDir(t.dir)
		if len(before) != len(after) {
			t.Fatalf("%d files at the revocation, %d later", len(before), len(after))
		}
		for _, entry := range after {
			if entry.Name() != "a.md" {
				os.Remove(filepath.Join(t.dir, entry.Name()))
			}
		}
	}
}

func TestBoardFileCallsAreLimitedPerBoardAndChecked(tt *testing.T) {
	t := newBoardFilesTest(tt)
	t.must("board.write", map[string]any{"html": "<p>x</p>"})
	grant := t.allow(t.parent, t.dir, "read-write", nil)
	_, revision := t.access(t.parent)
	for _, args := range []string{`{"path":1}`, `{"path":"a.md","folder":"/"}`, `null x`} {
		if _, code := t.call(t.parent, revision, grant.ID, "read", args); code != boardfiles.Invalid {
			t.Errorf("%s: %q", args, code)
		}
	}
	for _, args := range []string{`{"path":"a.md","version":"v"}`, `{"path":"a.md","version":"v","text":null}`} {
		if _, code := t.call(t.parent, revision, grant.ID, "write", args); code != boardfiles.Invalid {
			t.Errorf("write without text: %q", code)
		}
	}
	if _, code := t.call(t.parent, revision, grant.ID, "exec", `{}`); code != boardfiles.Invalid {
		t.Error(code)
	}
	if _, err := t.e.BoardFiles(context.Background(), t.parent, revision, grant.ID, "read", json.RawMessage(`{"path":"none.md"}`)); err == nil || strings.Contains(err.Error(), t.dir) {
		t.Errorf("a refusal must not name the folder: %v", err)
	}
	limited := 0
	started := time.Now()
	for range boardFileBurst + 40 {
		if _, code := t.call(t.parent, revision, grant.ID, "read", `{"path":"a.md"}`); code == boardfiles.RateLimited {
			limited++
		}
	}
	if passed := time.Since(started); passed < 2*time.Second && limited == 0 {
		t.Errorf("%d calls in %v were not limited", boardFileBurst+40, passed)
	}
	if t.e.boardFileRates[boardKey(t.parent)].left >= boardSearchCost {
		t.Skip("slow machine: the allowance came back")
	}
	if _, code := t.call(t.parent, revision, grant.ID, "search", `{"query":"notes"}`); code != boardfiles.RateLimited {
		t.Errorf("search after the burst: %q", code)
	}
}
