package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/provider"
)

// memoryCall runs a memory capability as conversation id, outside a step.
func memoryCall(e *Engine, id, method string, args map[string]string) (string, error) {
	raw, _ := json.Marshal(args)
	out, err := e.capability(context.Background(), id, method, raw)
	return string(out), err
}

// readBeforeWrite lets id replace path whole; a missing file is fine.
func readBeforeWrite(e *Engine, id, path string) {
	_, _ = memoryCall(e, id, "memory.read", map[string]string{"path": path})
}

func mustMemory(t *testing.T, e *Engine, id, method string, args map[string]string) string {
	t.Helper()
	out, err := memoryCall(e, id, method, args)
	if err != nil {
		t.Fatalf("%s by %s: %v", method, id, err)
	}
	return out
}

// refused checks the error and that nothing was committed.
func refused(t *testing.T, e *Engine, id, method string, args map[string]string, want string) {
	t.Helper()
	before := head(t, e)
	if _, err := memoryCall(e, id, method, args); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("%s by %s: %v, want %q", method, id, err, want)
	}
	if after := head(t, e); after != before {
		t.Fatalf("a refused %s committed", method)
	}
}

func memoryText(t *testing.T, e *Engine, path string) string {
	t.Helper()
	text, err := e.Memory.Read(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func seededMemory(t *testing.T, path, text string) *Engine {
	t.Helper()
	e, _ := reviewEngine(t, nil)
	memoryTestSetup(t, e)
	if err := e.Memory.Write(context.Background(), path, text, "seed"); err != nil {
		t.Fatal(err)
	}
	return e
}

// One conversation reads a file into a variable, another changes the file,
// and the first writes steps later, when its pin already holds the change.
func TestMemoryWriteFromAnEarlierStepIsRefused(t *testing.T) {
	for _, path := range []string{"notes/board.md", "board.md"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			var e *Engine
			var other string
			step := 0
			cells := []string{
				`import stead
path = "` + path + `"
text = stead.call("memory.read", path=path)`,
				`print("other work")`,
				`try:
    stead.call("memory.write", path=path, content=text.replace("a1", "A2"))
    raise AssertionError("stale write accepted")
except Exception as error:
    assert "changed after this conversation last read" in str(error) and "edit " + path in str(error), error
    told = True`,
				`assert told
text = stead.call("memory.read", path=path)
assert "B2" in text, text
done = stead.call("memory.write", path=path, content=text.replace("a1", "A2"))
assert done["path"] == path and done["characters"] == len(text), done
stead.call("memory.write", path=path, content=stead.call("memory.read", path=path) + "own\n")
print("all steps ok")`,
			}
			var last string
			p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
				last = r.Messages[len(r.Messages)-1].Text
				step++
				if step == 2 {
					mustMemory(t, e, other, "memory.read", map[string]string{"path": path})
					mustMemory(t, e, other, "memory.write", map[string]string{"path": path, "content": "a1\nmiddle\nB2\n", "message": "edit " + path})
				}
				if step > len(cells) {
					return provider.Result{Text: "done"}, nil
				}
				return provider.Result{ToolCalls: []provider.ToolCall{reviewCell(fmt.Sprint("c", step), cells[step-1])}}, nil
			})
			var id string
			e, id = reviewEngine(t, p)
			memoryTestSetup(t, e)
			var err error
			if other, err = e.StartConversation(ctx); err != nil {
				t.Fatal(err)
			}
			if err = e.Memory.Write(ctx, path, "a1\nmiddle\nb1\n", "seed"); err != nil {
				t.Fatal(err)
			}
			if _, err = e.Respond(ctx, id, "work"); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(last, "all steps ok") {
				t.Fatalf("last step: %s", last)
			}
			if got := memoryText(t, e, path); got != "A2\nmiddle\nB2\nown\n" {
				t.Fatalf("file %q", got)
			}
		})
	}
}

// A reread in the step that was refused still shows the step's pin, so the
// write is refused again; an edit in that step applies to the current text.
func TestMemoryEditInsideAStaleStep(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var other string
	step := 0
	var last string
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		step++
		last = r.Messages[len(r.Messages)-1].Text
		if step > 1 {
			return provider.Result{Text: "done"}, nil
		}
		// The step's pin is taken; now the file changes.
		mustMemory(t, e, other, "memory.edit", map[string]string{"path": "f.md", "old_str": "b1", "new_str": "B2"})
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c", `import stead
for _ in range(2):
    text = stead.call("memory.read", path="f.md")
    assert text == "a1\nb1\n", text
    try:
        stead.call("memory.write", path="f.md", content="mine\n")
        raise AssertionError("stale write accepted")
    except Exception as error:
        assert "next step" in str(error), error
stead.memory.edit("f.md", "a1", "A2")
await stead.a.memory.append("f.md", "c")
try:
    stead.agents.send("child", "hello")
    raise AssertionError("positional agents.send accepted")
except TypeError as error:
    assert "keyword arguments only: dedup_key; recipient_id; text." in str(error), error
assert stead.call("memory.read", path="f.md") == "A2\nB2\nc\n"
print("edits ok")`)}}, nil
	})
	var id string
	e, id = reviewEngine(t, p)
	memoryTestSetup(t, e)
	var err error
	if other, err = e.StartConversation(ctx); err != nil {
		t.Fatal(err)
	}
	if err = e.Memory.Write(ctx, "f.md", "a1\nb1\n", "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "work"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(last, "edits ok") || memoryText(t, e, "f.md") != "A2\nB2\nc\n" {
		t.Fatalf("last %s, file %q", last, memoryText(t, e, "f.md"))
	}
}

func TestMemoryWriteNeedsTheSeenVersion(t *testing.T) {
	const path = "notes/f.md"
	at := map[string]string{"path": path}
	write := func(text string) map[string]string { return map[string]string{"path": path, "content": text} }
	edit := func(old, text string) map[string]string {
		return map[string]string{"path": path, "old_str": old, "new_str": text}
	}
	e := seededMemory(t, path, "one\ntwo\n")

	refused(t, e, "a", "memory.write", write("x\n"), "no record that this conversation read it")
	mustMemory(t, e, "a", "memory.read", at)
	mustMemory(t, e, "a", "memory.write", write("one\ntwo\nthree\n"))
	mustMemory(t, e, "a", "memory.write", write("one\ntwo\n")) // own write counts as seen

	// An edit over a foreign change keeps it and does not count as reading it.
	mustMemory(t, e, "b", "memory.edit", edit("two", "TWO"))
	mustMemory(t, e, "a", "memory.edit", edit("one", "ONE"))
	refused(t, e, "a", "memory.write", write("ONE\ntwo\n"), "changed after")
	refused(t, e, "b", "memory.write", write("one\nTWO\n"), "no record that this conversation read it") // an edit is not a read
	if got := memoryText(t, e, path); got != "ONE\nTWO\n" {
		t.Fatalf("file %q", got)
	}
	// Without a foreign change, own edits keep the file seen.
	mustMemory(t, e, "a", "memory.read", at)
	mustMemory(t, e, "a", "memory.edit", edit("ONE", "1"))
	mustMemory(t, e, "a", "memory.append", map[string]string{"path": path, "text": "3"})
	mustMemory(t, e, "a", "memory.write", write("1\n"))

	// A restart forgets what was read.
	e.memorySeen.files = nil
	refused(t, e, "a", "memory.write", write("2\n"), "no record that this conversation read it")

	// Deleted by another: neither a write nor an append brings it back unseen.
	mustMemory(t, e, "a", "memory.read", at)
	mustMemory(t, e, "b", "memory.delete", at)
	for _, restarted := range []bool{false, true} {
		if restarted {
			e.memorySeen.files = nil
		}
		refused(t, e, "a", "memory.write", write("2\n"), "was deleted (commit "+short(head(t, e)))
		refused(t, e, "a", "memory.append", map[string]string{"path": path, "text": "x"}, "was deleted")
	}
	if _, err := memoryCall(e, "a", "memory.read", at); err == nil {
		t.Fatal("deleted file readable")
	}
	mustMemory(t, e, "a", "memory.write", write("again\n"))

	// Deleted here, recreated by another.
	mustMemory(t, e, "a", "memory.delete", at)
	refused(t, e, "b", "memory.write", write("b's\n"), "was deleted")
	readBeforeWrite(e, "b", path) // reports that the file is missing
	mustMemory(t, e, "b", "memory.write", write("b's\n"))
	refused(t, e, "a", "memory.write", write("a's\n"), "changed after")

	// An own edit over unseen text voids the older record, also when that
	// older state, here a missing file, comes back.
	back := func(text string) map[string]string { return map[string]string{"path": "back.md", "content": text} }
	readBeforeWrite(e, "a", "back.md")
	mustMemory(t, e, "b", "memory.write", back("b1\n"))
	mustMemory(t, e, "a", "memory.edit", map[string]string{"path": "back.md", "old_str": "b1", "new_str": "B1"})
	mustMemory(t, e, "b", "memory.delete", map[string]string{"path": "back.md"})
	refused(t, e, "a", "memory.write", back("a\n"), "was deleted")

	// Two conversations create the same file.
	fresh := func(text string) map[string]string { return map[string]string{"path": "new.md", "content": text} }
	mustMemory(t, e, "a", "memory.write", fresh("a\n"))
	refused(t, e, "b", "memory.write", fresh("b\n"), "no record that this conversation read it")
}

func TestMemoryEditAndAppendContract(t *testing.T) {
	const path = "notes/f.md"
	e := seededMemory(t, path, "aaa\nend")
	edit := func(old, text string) map[string]string {
		return map[string]string{"path": path, "old_str": old, "new_str": text}
	}
	refused(t, e, "a", "memory.edit", edit("zzz", "y"), "not in the current text")
	refused(t, e, "a", "memory.edit", edit("aa", "y"), "more than once") // overlapping
	refused(t, e, "a", "memory.edit", edit("", "y"), "invalid arguments")
	refused(t, e, "a", "memory.edit", edit("end", "end"), "invalid arguments")
	refused(t, e, "a", "memory.edit", map[string]string{"path": path, "old_str": "end"}, "invalid arguments")
	refused(t, e, "a", "memory.edit", map[string]string{"path": path, "old_str": "end", "new_str": "", "all": "x"}, "invalid arguments")
	refused(t, e, "a", "memory.edit", map[string]string{"path": "none.md", "old_str": "a", "new_str": "b"}, "does not exist")
	refused(t, e, "a", "memory.append", map[string]string{"path": path, "text": " \n"}, "invalid arguments")
	refused(t, e, "a", "memory.append", map[string]string{"path": path, "text": strings.Repeat("x", 20000)}, "exceeds 20000 characters")
	refused(t, e, "a", "memory.append", map[string]string{"path": "../x.md", "text": "x"}, "invalid memory")
	out := mustMemory(t, e, "a", "memory.append", map[string]string{"path": path, "text": "é"})
	if !strings.Contains(out, `"characters":10`) || !strings.Contains(out, head(t, e)) {
		t.Fatalf("append returned %s", out)
	}
	mustMemory(t, e, "a", "memory.edit", edit("aaa\n", ""))
	mustMemory(t, e, "a", "memory.append", map[string]string{"path": "day/1.md", "text": "first\n"})
	if got := memoryText(t, e, path) + memoryText(t, e, "day/1.md"); got != "end\né\nfirst\n" {
		t.Fatalf("files %q", got)
	}
}

// Many conversations at once: every edit and append survives.
func TestMemoryEditsAndAppendsRace(t *testing.T) {
	const n = 8
	var rows strings.Builder
	for i := range n {
		fmt.Fprintf(&rows, "row%d: old\n", i)
	}
	e := seededMemory(t, "board.md", rows.String())
	var wait sync.WaitGroup
	for i := range n {
		for _, call := range []struct {
			method string
			args   map[string]string
		}{
			{"memory.edit", map[string]string{"path": "board.md", "old_str": fmt.Sprintf("row%d: old", i), "new_str": fmt.Sprintf("row%d: new", i)}},
			{"memory.append", map[string]string{"path": "day.md", "text": fmt.Sprintf("line%d", i)}},
		} {
			wait.Add(1)
			go func() {
				defer wait.Done()
				if _, err := memoryCall(e, fmt.Sprint("conversation-", i), call.method, call.args); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wait.Wait()
	board, day := memoryText(t, e, "board.md"), memoryText(t, e, "day.md")
	for i := range n {
		if !strings.Contains(board, fmt.Sprintf("row%d: new\n", i)) || !strings.Contains(day, fmt.Sprintf("line%d\n", i)) {
			t.Fatalf("lost %d:\n%s\n%s", i, board, day)
		}
	}
}

// Racing whole writes from the same version: exactly one wins, the rest are told.
func TestMemoryWholeWritesRace(t *testing.T) {
	const n = 6
	e := seededMemory(t, "board.md", "start\n")
	for i := range n {
		mustMemory(t, e, fmt.Sprint(i), "memory.read", map[string]string{"path": "board.md"})
	}
	errs := make([]error, n)
	var wait sync.WaitGroup
	for i := range n {
		wait.Add(1)
		go func() {
			defer wait.Done()
			_, errs[i] = memoryCall(e, fmt.Sprint(i), "memory.write", map[string]string{"path": "board.md", "content": fmt.Sprint(i, "\n")})
		}()
	}
	wait.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else if !strings.Contains(err.Error(), "changed after") {
			t.Error(err)
		}
	}
	if won != 1 {
		t.Fatalf("%d writes won", won)
	}
}

// A path that differs only in letter case names the same disk file on a
// case-insensitive volume and would leave the worktree dirty for good.
func TestMemoryPathCaseVariant(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "probe")
	if err := os.WriteFile(probe, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(probe), "PROBE")); err != nil {
		t.Skip("case-sensitive volume")
	}
	e := seededMemory(t, "notes/f.md", "text\n")
	refused(t, e, "a", "memory.write", map[string]string{"path": "notes/F.md", "content": "x\n"}, "is the existing file notes/f.md")
	refused(t, e, "a", "memory.append", map[string]string{"path": "Notes/f.md", "text": "x"}, "is the existing file notes/f.md")
	mustMemory(t, e, "a", "memory.delete", map[string]string{"path": "notes/f.md"})
	mustMemory(t, e, "a", "memory.write", map[string]string{"path": "notes/F.md", "content": "renamed\n"})
}

// An own edit that lands on a change the Resident was not told about yet
// must not hide it behind "changed by you".
func TestResidentLearnsTheForeignChangeUnderItsOwnEdit(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var other string
	e, id, requests := residentMemoryEngine(t, func(n int, r provider.Request) provider.Result {
		if n == 1 {
			mustMemory(t, e, other, "memory.edit", map[string]string{"path": "facts.md", "old_str": "theirs: old", "new_str": "theirs: FOREIGN"})
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c", `import stead
stead.call("memory.edit", path="facts.md", old_str="mine: old", new_str="mine: new")`)}}
		}
		return provider.Result{Text: "ok"}
	})
	if err := e.Memory.Write(ctx, "facts.md", "mine: old\n"+strings.Repeat("A standing line.\n", 40)+"theirs: old\n", "seed"); err != nil {
		t.Fatal(err)
	}
	var err error
	if other, err = e.StartConversation(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "work"); err != nil {
		t.Fatal(err)
	}
	rows := memoryRows(t, e, id)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, "changed by you and another conversation") || !strings.Contains(rows[0].Text, "+theirs: FOREIGN") {
		t.Fatalf("rows %+v", rows)
	}
	if len(*requests) != 2 {
		t.Fatalf("%d requests", len(*requests))
	}
}
