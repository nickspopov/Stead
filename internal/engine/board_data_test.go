package engine

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestBoardSharedData(t *testing.T) {
	e, _, id := roleEngine(t)
	e.Config.BoardHome = t.TempDir()
	e.Config.Python = os.Getenv("STEAD_TEST_PYTHON")
	if e.Config.Python == "" {
		t.Skip("STEAD_TEST_PYTHON is not set")
	}
	ctx := t.Context()
	call := func(method, args string) string {
		t.Helper()
		r, err := e.capability(ctx, id, method, json.RawMessage(args))
		if err != nil {
			t.Fatal(method, err)
		}
		return string(r)
	}
	call("board.source.create", `{"name":"metrics","python":"open('runs','a').write('x'); print(42)","refresh":60}`)
	if list := call("board.source.list", `{}`); list != `["metrics"]` {
		t.Fatal(list)
	}
	call("board.write", `{"name":"overview","html":"<p>{{ sys }}</p>","sources":{"sys":"metrics","bad":{"python":"raise SystemExit(1)"}}}`)
	call("board.write", `{"html":"<p>Preview</p>","source":"metrics"}`)
	global := "global:overview"
	if err := e.SetBoardState(ctx, id, 1, json.RawMessage(`{"tab":2}`)); err != nil {
		t.Fatal(err)
	}
	read := func(key string) boardSnapshot {
		t.Helper()
		b, err := e.ReadBoard(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := e.BoardData(ctx, key, b.Revision, false)
		if err != nil {
			t.Fatal(err)
		}
		var s boardSnapshot
		if err = json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		a, b := read(global), read(id)
		if !a.Sources["sys"].Running && !a.Sources["bad"].Running && !b.Sources["$"].Running {
			if string(a.Data) != `{"sys":42}` || string(b.Data) != "42" || a.Sources["bad"].Error == "" || a.Sources["sys"].UpdatedAt == "" {
				t.Fatalf("global=%+v conversation=%+v", a, b)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("board data did not arrive")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if runs, err := os.ReadFile(filepath.Join(e.Config.BoardHome, "sources", "metrics", "runs")); err != nil || string(runs) != "x" {
		t.Fatalf("runs=%q err=%v", runs, err)
	}
	b, err := e.ReadBoard(ctx, id)
	if err != nil || b.Revision != 1 || string(b.State) != `{"tab":2}` {
		t.Fatalf("changed board: %+v %v", b, err)
	}
	if _, err = e.capability(ctx, id, "board.publish", json.RawMessage(`{"data":true}`)); err == nil {
		t.Fatal("published to pull board")
	}
}

func TestBoardPublishRevision(t *testing.T) {
	e, _, id := roleEngine(t)
	ctx := t.Context()
	write := func() {
		t.Helper()
		if _, err := e.capability(ctx, id, "board.write", json.RawMessage(`{"html":"<p>value</p>","data":1}`)); err != nil {
			t.Fatal(err)
		}
	}
	write()
	observed := &boardEvents{}
	e.Observer = observed
	publish := func(id string) error {
		_, err := e.capability(ctx, id, "board.publish", json.RawMessage(`{"revision":1,"data":0}`))
		return err
	}
	child, err := spawnWithRole(t, e, id, `{"name":"observer","prompt":"inspect"}`)
	if err != nil {
		t.Fatal(err)
	}
	if publish(child.ID) == nil {
		t.Fatal("child published")
	}
	if err := publish(id); err != nil {
		t.Fatal(err)
	}
	if len(observed.events) != 1 || observed.events[0].Kind != EventBoardChanged || observed.events[0].ConversationID != id {
		t.Fatal("publish did not signal the viewed board", observed.events)
	}
	snapshot := func(rev int64) boardSnapshot {
		t.Helper()
		raw, err := e.BoardData(ctx, id, rev, false)
		if err != nil {
			t.Fatal(err)
		}
		var s boardSnapshot
		if err := json.Unmarshal(raw, &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if s := snapshot(1); string(s.Data) != "0" || s.Version == "" {
		t.Fatalf("snapshot %+v", s)
	}
	if got := boardCall(t, e, id, "board.read", `{}`); got["data"] != float64(0) || got["updated_at"] != snapshot(1).Sources["$"].UpdatedAt {
		t.Fatalf("read after publish: %v", got)
	}
	write()
	if err := publish(id); !errors.Is(err, ErrBoardConflict) {
		t.Fatalf("stale publish: %v", err)
	}
	if s := snapshot(2); s.Data != nil {
		t.Fatal("stale push leaked to replacement")
	}
	if got := boardCall(t, e, id, "board.read", `{}`); got["data"] != float64(1) {
		t.Fatalf("read after replacement: %v", got)
	}
}
