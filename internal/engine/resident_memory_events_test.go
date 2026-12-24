package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// cacheBytes serializes what a provider caches by prefix: the system text,
// then each message in order.
func cacheBytes(r provider.Request) []byte {
	out, _ := json.Marshal(r.System)
	for _, m := range r.Messages {
		data, _ := json.Marshal(m)
		out = append(out, data...)
	}
	return out
}

// prefixUsage is what a prefix cache reports for cur after prev: the common
// prefix is read, the rest written.
func prefixUsage(prev, cur provider.Request) (read, write int) {
	a, b := cacheBytes(prev), cacheBytes(cur)
	for read < len(a) && read < len(b) && a[read] == b[read] {
		read++
	}
	return read, len(b) - read
}

// requireExtension fails unless cur keeps prev's system text byte for byte
// and extends its messages, so a prefix cache reads all of prev.
func requireExtension(t *testing.T, label string, prev, cur provider.Request) {
	t.Helper()
	if prev.System != cur.System {
		t.Fatalf("%s: system text changed:\n--- before\n%s\n--- after\n%s", label, prev.System, cur.System)
	}
	if len(cur.Messages) <= len(prev.Messages) || !reflect.DeepEqual(cur.Messages[:len(prev.Messages)], prev.Messages) {
		t.Fatalf("%s: messages do not extend the previous request", label)
	}
	if read, _ := prefixUsage(prev, cur); read != len(cacheBytes(prev)) {
		t.Fatalf("%s: cache read %d of %d bytes", label, read, len(cacheBytes(prev)))
	}
}

// residentMemoryEngine is a Resident with real committed memory, a Python
// kernel and a scripted provider that records every request.
func residentMemoryEngine(t *testing.T, reply func(n int, r provider.Request) provider.Result) (*Engine, string, *[]provider.Request) {
	t.Helper()
	var requests []provider.Request
	e, _ := reviewEngine(t, reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		return reply(len(requests), r), nil
	}))
	memoryTestSetup(t, e)
	id, err := e.Store.CreateResident(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return e, id, &requests
}

func answer(int, provider.Request) provider.Result { return provider.Result{Text: "ok"} }

// memoryRows returns the conversation's memory-update rows.
func memoryRows(t *testing.T, e *Engine, id string) []store.Message {
	t.Helper()
	messages, err := e.Store.Messages(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var rows []store.Message
	for _, m := range messages {
		if m.Source.Kind == "host" && m.Source.Event == "memory-update" {
			rows = append(rows, m)
		}
	}
	return rows
}

func memoryCursor(t *testing.T, e *Engine, id string) contextmanager.MemoryCursor {
	t.Helper()
	cursor, found, err := e.Context.MemoryCursor(context.Background(), id)
	if err != nil || !found {
		t.Fatalf("cursor found=%v: %v", found, err)
	}
	return cursor
}

// foreignWrite reads and commits through the capability, as another conversation's cell does.
func foreignWrite(t *testing.T, e *Engine, writer, path, content string) {
	t.Helper()
	readBeforeWrite(e, writer, path)
	args, _ := json.Marshal(map[string]string{"path": path, "content": content, "message": "edit " + path})
	if _, err := e.capability(context.Background(), writer, "memory.write", args); err != nil {
		t.Fatal(err)
	}
}

// tell brings the cursor up to date as the start of a run does.
func tell(t *testing.T, e *Engine, id string) {
	t.Helper()
	if err := e.reconcileMemory(context.Background(), id, "", nil); err != nil {
		t.Fatal(err)
	}
}

func head(t *testing.T, e *Engine) string {
	t.Helper()
	revision, err := e.Memory.Revision(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return revision
}

// T1: the Resident writes memory and notes in a tool loop; every later
// request of the turn and the next turn's first request extend the one
// before. Own changes are named by path, without their content.
func TestResidentOwnMemoryWriteKeepsPrefix(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, func(n int, r provider.Request) provider.Result {
		if n == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("w1", `import stead
stead.call("memory.write", path="facts.md", content="# Facts\n\nOWN-RULE\n", message="own rule")
stead.call("session.notes.write", content="NOTE-ONE")`)}}
		}
		return provider.Result{Text: "ok"}
	})
	if _, err := e.Respond(ctx, id, "remember"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "again"); err != nil {
		t.Fatal(err)
	}
	r := *requests
	if len(r) != 3 {
		t.Fatalf("%d requests", len(r))
	}
	requireExtension(t, "same turn", r[0], r[1])
	requireExtension(t, "next turn", r[1], r[2])
	rows := memoryRows(t, e, id)
	if len(rows) != 1 {
		t.Fatalf("%d memory-update rows", len(rows))
	}
	text := rows[0].Text
	for _, want := range []string{"[host memory-update]", "- facts.md — new by you (\"own rule\")", "- session notes — replaced by you"} {
		if !strings.Contains(text, want) {
			t.Fatalf("row lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "OWN-RULE") || strings.Contains(text, "NOTE-ONE") || strings.Contains(r[2].System, "OWN-RULE") {
		t.Fatalf("own content repeated:\n%s", text)
	}
	if last := r[1].Messages[len(r[1].Messages)-1]; last.Role != "user" || !strings.HasPrefix(last.Text, "[host memory-update]") {
		t.Fatalf("the row is not the step's newest message: %+v", last)
	}
	if c := memoryCursor(t, e, id); c.Seen != head(t, e) || c.Notes != "" || len(c.Live) != 1 || c.Live[0] != rows[0].ID {
		t.Fatalf("cursor %+v", c)
	}
}

// T2: commits by several writers while the Resident is idle write nothing and
// start no run. The next run tells the net change of each file in one row
// before its input, with every writer and the time of the last edit; a file
// that is back at its old text is not named, and the prefix extends.
func TestIdleCommitsBecomeOneRowBeforeTheNextInput(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	filler := strings.Repeat("A standing line of the file.\n", 40)
	if err := e.Memory.Write(ctx, "facts.md", "# Facts\n"+filler, "seed"); err != nil {
		t.Fatal(err)
	}
	if err := e.Memory.Write(ctx, "undone.md", "before\n", "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	run, _, err := e.Store.LatestRun(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "facts.md", "# Facts\nDRAFT\n"+filler)
	foreignWrite(t, e, other, "undone.md", "between\n")
	if err = e.Memory.Write(ctx, "facts.md", "# Facts\nFINAL\n"+filler, "manual edit"); err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "undone.md", "before\n")
	foreignWrite(t, e, other, "notes/new.md", "NEW-FILE\n")
	if latest, _, _ := e.Store.LatestRun(ctx, id); latest != run || len(*requests) != 1 || len(memoryRows(t, e, id)) != 0 {
		t.Fatalf("a commit reached the idle Resident: run %s, %d requests, %d rows", latest, len(*requests), len(memoryRows(t, e, id)))
	}
	changes, err := e.Memory.ChangesAt(ctx, memoryCursor(t, e, id).Seen, head(t, e))
	if err != nil {
		t.Fatal(err)
	}
	edited := contextmanager.Clock(changes.Files[0].CommittedNS)
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	rows := memoryRows(t, e, id)
	if len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
	text := rows[0].Text
	for _, want := range []string{
		"- facts.md — changed by an unknown writer and another conversation (\"manual edit\"), last edit " + edited + ", diff:\n    @@", "+FINAL",
		"- notes/new.md — new by another conversation (\"edit notes/new.md\"), last edit ", "NEW-FILE",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("row lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "DRAFT") || strings.Contains(text, "undone.md") {
		t.Fatalf("row tells more than the net change:\n%s", text)
	}
	r := *requests
	requireExtension(t, "after idle commits", r[0], r[1])
	if tail := r[1].Messages[len(r[1].Messages)-2:]; !strings.HasPrefix(tail[0].Text, text) || !strings.HasPrefix(tail[1].Text, "second") {
		t.Fatalf("the row does not stand before the input: %+v", tail)
	}
	if c := memoryCursor(t, e, id); c.Seen != head(t, e) || !slices.Equal(c.Live, []int64{rows[0].ID}) {
		t.Fatalf("cursor %+v", c)
	}
}

// Idle commits that cancel out write no row, and the cursor still moves.
func TestUndoneIdleCommitsWriteNoRow(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if err := e.Memory.Write(ctx, "facts.md", "before\n", "seed"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "facts.md", "between\n")
	foreignWrite(t, e, other, "facts.md", "before\n")
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	if rows, c := memoryRows(t, e, id), memoryCursor(t, e, id); len(rows) != 0 || c.Seen != head(t, e) {
		t.Fatalf("rows %+v, cursor %+v", rows, c)
	}
	requireExtension(t, "after undone commits", (*requests)[0], (*requests)[1])
}

// A successful reflector is deleted before the Resident's next run; the row
// still names it, beside the other writers of the path.
func TestIdleRowNamesDeletedReflectorAmongWriters(t *testing.T) {
	ctx := context.Background()
	f := newReflectionFixture(t)
	if err := f.e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	id, err := f.e.Store.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	f.setReflector(func(_ context.Context, r provider.Request) (provider.Result, error) {
		foreignWrite(t, f.e, r.Conversation, "facts.md", "one\n")
		return provider.Result{Text: "added\n" + reflectionCommitted}, nil
	})
	f.turn("first")
	f.compacted()
	f.turn("second")
	f.settled("committed")
	f.childrenDeleted()
	foreignWrite(t, f.e, f.root, "facts.md", "one\ntwo\n")
	foreignWrite(t, f.e, id, "facts.md", "one\ntwo\nthree\n")
	if _, err = f.e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	rows := memoryRows(t, f.e, id)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, "- facts.md — new by you, another conversation and reflection (") {
		t.Fatalf("rows %+v", rows)
	}
}

// A commit that lands while an input starts its run is told once, by the
// run's first step.
func TestCommitWhileAnInputArrivesIsToldOnce(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	e.Observer = observerFunc(func(event Event) {
		if event.Kind == EventRunStarted && len(*requests) == 1 {
			foreignWrite(t, e, other, "facts.md", "ARRIVED\n")
		}
	})
	for _, text := range []string{"second", "third"} {
		if _, err = e.Respond(ctx, id, text); err != nil {
			t.Fatal(err)
		}
	}
	r := *requests
	if last := r[1].Messages[len(r[1].Messages)-1]; !strings.Contains(last.Text, "ARRIVED") || len(memoryRows(t, e, id)) != 1 {
		t.Fatalf("%d rows, last message %+v", len(memoryRows(t, e, id)), last)
	}
	requireExtension(t, "second", r[0], r[1])
	requireExtension(t, "third", r[1], r[2])
}

// A commit during a running turn waits for the run's next step: it never
// lands between a tool call and its result.
func TestCommitDuringRunJoinsTheNextStep(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var other string
	e, id, requests := residentMemoryEngine(t, func(n int, r provider.Request) provider.Result {
		if n == 1 {
			foreignWrite(t, e, other, "facts.md", "# Facts\n\nMID-RUN\n")
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("c1", `print("tool")`)}}
		}
		return provider.Result{Text: "ok"}
	})
	var err error
	if other, err = e.StartConversation(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "work"); err != nil {
		t.Fatal(err)
	}
	r := *requests
	requireExtension(t, "tool step", r[0], r[1])
	tail := r[1].Messages[len(r[0].Messages):]
	if len(tail) != 4 || tail[1].ToolCallID != "c1" || tail[2].Role != "tool" || !strings.Contains(tail[3].Text, "MID-RUN") {
		t.Fatalf("step rows %+v", tail)
	}
}

// A commit during the run's final step is told by the next run, and a
// blank commit message still leaves the row with a class, not an ID.
func TestCommitDuringFinalStepIsToldByTheNextRun(t *testing.T) {
	ctx := context.Background()
	var e *Engine
	var other string
	e, id, _ := residentMemoryEngine(t, func(n int, r provider.Request) provider.Result {
		if n > 1 {
			return provider.Result{Text: "ok"}
		}
		args, _ := json.Marshal(map[string]string{"path": "facts.md", "content": "# Facts\n\nLATE\n", "message": "  \n"})
		if _, err := e.capability(context.Background(), other, "memory.write", args); err != nil {
			t.Error(err)
		}
		return provider.Result{Text: "ok"}
	})
	var err error
	if other, err = e.StartConversation(ctx); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"answer", "next"} {
		if _, err = e.Respond(ctx, id, text); err != nil {
			t.Fatal(err)
		}
	}
	rows := memoryRows(t, e, id)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, "- facts.md — new by another conversation (\"Update agent memory\")") || strings.Contains(rows[0].Text, other) {
		t.Fatalf("rows %+v", rows)
	}
	if c := memoryCursor(t, e, id); c.Seen != head(t, e) {
		t.Fatalf("cursor %+v", c)
	}
}

// One row stays within memoryUpdateLimit however many files changed.
func TestMemoryUpdateRowIsBounded(t *testing.T) {
	ctx := context.Background()
	e, id, _ := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	snapshot, err := e.Memory.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for i := range 150 {
		files[fmt.Sprintf("imports/batch/%03d-%s.md", i, strings.Repeat("x", 90))] = strings.Repeat("body line\n", 30)
	}
	if _, err = e.Memory.CommitAt(ctx, snapshot.Revision, files, nil, "bulk import"); err != nil {
		t.Fatal(err)
	}
	tell(t, e, id)
	rows := memoryRows(t, e, id)
	if len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
	if n := utf8.RuneCountInString(rows[0].Text); n > memoryUpdateLimit || !strings.Contains(rows[0].Text, " more changed files;") {
		t.Fatalf("row of %d characters:\n%s", n, rows[0].Text[len(rows[0].Text)-300:])
	}
}

// A commit by a writer outside Stead is told once.
func TestCommitOutsideSteadIsToldOnce(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	if err := e.Memory.Write(ctx, "facts.md", "# Facts\n\nUNTOLD\n", "manual edit"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	tell(t, e, id)
	rows := memoryRows(t, e, id)
	if len(rows) != 1 || !strings.Contains(rows[0].Text, "- facts.md — new by an unknown writer") || !strings.Contains(rows[0].Text, "UNTOLD") {
		t.Fatalf("rows %+v", rows)
	}
	requireExtension(t, "reconciled", (*requests)[0], (*requests)[1])
}

// T5: once a fold swallowed a live row, the next reconcile appends one
// cumulative row with every change since the snapshot, own ones included,
// and the system text stays as it was.
func TestFoldedLiveRowIsRestatedCumulatively(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, func(n int, r provider.Request) provider.Result {
		if n == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("w1", `import stead
stead.call("memory.write", path="facts.md", content="# Facts\n\nOWN-RULE\n", message="own rule")`)}}
		}
		return provider.Result{Text: "ok"}
	})
	if _, err := e.Respond(ctx, id, "remember"); err != nil {
		t.Fatal(err)
	}
	live := memoryCursor(t, e, id).Live
	key := "context:projection:" + id
	accepted, err := e.Store.GetState(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	// Stand in for an accepted layout whose folds cover the live row.
	var p map[string]any
	if err = json.Unmarshal(accepted, &p); err != nil {
		t.Fatal(err)
	}
	manifest := p["manifest"].(map[string]any)
	manifest["summaryThrough"], manifest["historyIDs"] = live[0], []int64{}
	folded, _ := json.Marshal(p)
	if err = e.Store.PutState(ctx, key, folded); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "human.md", "# Human\n\nFOREIGN\n")
	tell(t, e, id)
	rows := memoryRows(t, e, id)
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	text := rows[1].Text
	for _, want := range []string{"All changes since the snapshot", "replaces earlier memory-update messages", "facts.md — new by you", "OWN-RULE", "human.md — changed by another conversation", "FOREIGN"} {
		if !strings.Contains(text, want) {
			t.Fatalf("cumulative row lacks %q:\n%s", want, text)
		}
	}
	if c := memoryCursor(t, e, id); len(c.Live) != 1 || c.Live[0] != rows[1].ID {
		t.Fatalf("cursor %+v", c)
	}
	if err = e.Store.PutState(ctx, key, accepted); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "again"); err != nil {
		t.Fatal(err)
	}
	r := *requests
	requireExtension(t, "after the cumulative row", r[1], r[2])
}

// T6: a cold cache rebases the snapshot once at the next run's first step;
// the turn after it extends again.
func TestColdCacheRebasesOnce(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "facts.md", "# Facts\n\nFOREIGN-RULE\n")
	key := "context:projection:" + id
	accepted, err := e.Store.GetState(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err = json.Unmarshal(accepted, &p); err != nil {
		t.Fatal(err)
	}
	p["manifest"].(map[string]any)["builtNS"] = time.Now().Add(-2 * time.Hour).UnixNano()
	old, _ := json.Marshal(p)
	if err = e.Store.PutState(ctx, key, old); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "second"); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "third"); err != nil {
		t.Fatal(err)
	}
	r := *requests
	if r[0].System == r[1].System || !strings.Contains(r[1].System, "FOREIGN-RULE") {
		t.Fatal("a cold cache did not rebase the snapshot")
	}
	requireExtension(t, "after the rebase", r[1], r[2])
	if c := memoryCursor(t, e, id); c.Base != head(t, e) || len(c.Live) != 0 {
		t.Fatalf("cursor %+v", c)
	}
}

// Off is read-only: commits write no row and leave the cursor. The next On
// is a new epoch, so its first step rebases and says what changed.
func TestOffWritesNothingAndOnRebases(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	before, err := e.Store.GetState(ctx, contextmanager.MemoryCursorKey(id))
	if err != nil {
		t.Fatal(err)
	}
	if err = e.BeginResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if err = e.FinishResidentStop(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "facts.md", "# Facts\n\nWHILE-OFF\n")
	after, err := e.Store.GetState(ctx, contextmanager.MemoryCursorKey(id))
	if err != nil || string(after) != string(before) || len(memoryRows(t, e, id)) != 0 {
		t.Fatalf("Off wrote: cursor changed %v, %d rows (%v)", string(after) != string(before), len(memoryRows(t, e, id)), err)
	}
	if err = e.StartResident(ctx, id, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "back"); err != nil {
		t.Fatal(err)
	}
	r := *requests
	rows := memoryRows(t, e, id)
	if !strings.Contains(r[1].System, "WHILE-OFF") || len(rows) != 1 || !strings.Contains(rows[0].Text, "rebased") || !strings.Contains(rows[0].Text, "- facts.md — new by another conversation") || strings.Contains(rows[0].Text, "WHILE-OFF") {
		t.Fatalf("On did not rebase with a path list: rows %+v", rows)
	}
	if c := memoryCursor(t, e, id); c.Epoch != 2 || c.Base != head(t, e) {
		t.Fatalf("cursor %+v", c)
	}
}

// A restart keeps the cursor: a new engine on the same store and memory tells
// the commits made before it and extends the prefix instead of rebasing.
func TestRestartKeepsTheCursor(t *testing.T) {
	ctx := context.Background()
	e, id, requests := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, e, other, "facts.md", "# Facts\n\nFOREIGN-RULE\n")
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Provider: e.Provider, Config: e.Config, Memory: e.Memory}
	if err = restarted.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close() })
	if _, err = restarted.Respond(ctx, id, "after restart"); err != nil {
		t.Fatal(err)
	}
	if rows := memoryRows(t, e, id); len(rows) != 1 || !strings.Contains(rows[0].Text, "FOREIGN-RULE") {
		t.Fatalf("rows %+v", rows)
	}
	requireExtension(t, "after restart", (*requests)[0], (*requests)[1])
}

// The rebase decision: only a prefix rebuilt anyway moves the snapshot.
func TestMemoryRebaseReasons(t *testing.T) {
	pinned := contextmanager.MemoryCursor{Epoch: 3, Prefix: "p", Base: "b", Notes: "n", Seen: "s"}
	for _, c := range []struct {
		name     string
		cursor   contextmanager.MemoryCursor
		found    bool
		start    memoryStart
		gone     bool
		head     string
		notes    string
		expected string
	}{
		{"warm with changes", pinned, true, memoryStart{prefix: "p"}, false, "h", "m", ""},
		{"nothing pinned", contextmanager.MemoryCursor{}, false, memoryStart{prefix: "p"}, false, "b", "n", "unpinned"},
		{"new epoch", contextmanager.MemoryCursor{Epoch: 2, Prefix: "p", Base: "b", Notes: "n"}, true, memoryStart{prefix: "p"}, false, "b", "n", "epoch"},
		{"base prompt or model", pinned, true, memoryStart{prefix: "q"}, false, "b", "n", "prefix"},
		{"base gone", pinned, true, memoryStart{prefix: "p"}, true, "h", "n", "base missing"},
		{"cold with changes", pinned, true, memoryStart{prefix: "p", cold: true}, false, "h", "n", "cold"},
		{"cold with notes", pinned, true, memoryStart{prefix: "p", cold: true}, false, "b", "m", "cold"},
		{"cold and current", pinned, true, memoryStart{prefix: "p", cold: true}, false, "b", "n", ""},
	} {
		if got := memoryRebase(c.cursor, c.found, 3, c.start, c.gone, c.head, c.notes); got != c.expected {
			t.Errorf("%s: %q, want %q", c.name, got, c.expected)
		}
	}
}

// T4: a turn that wrote memory and notes arms prewarm, and a later commit by
// another conversation leaves it armed: the replay is the final request and
// its hit keeps the cache counted as warm.
func TestPrewarmArmedAfterMemoryWritingTurn(t *testing.T) {
	ctx := context.Background()
	f := newWarmFixture(t)
	f.p.reply = func(r provider.Request) (provider.Result, error) {
		if completes, _ := f.p.calls(); len(completes) == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("w", `import stead
stead.call("memory.write", path="facts.md", content="# Facts\n\nOWN\n")
stead.call("session.notes.write", content="NOTE")`)}, Usage: &provider.Usage{Input: 20, Output: 5, CacheWrite: 6000}}, nil
		}
		return provider.Result{Text: "answer", PrewarmBinding: "test-binding", Usage: &provider.Usage{Input: 20, Output: 5, CacheRead: 6000}}, nil
	}
	if err := f.turn("first"); err != nil {
		t.Fatal(err)
	}
	at := f.idleSince()
	other, err := f.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, f.e, other, "notes/later.md", "# Later\n")
	if rows := memoryRows(t, f.e, f.id); len(rows) != 1 {
		t.Fatalf("%d memory-update rows", len(rows))
	}
	now := at.Add(46 * time.Minute)
	if err = f.tick(now); err != nil {
		t.Fatal(err)
	}
	completes, warms := f.p.calls()
	if len(warms) != 1 || !reflect.DeepEqual(warms[0], completes[1]) {
		t.Fatalf("%d maintenance calls, want one replay of the final request", len(warms))
	}
	f.e.mu.Lock()
	hit := f.e.sessions[f.id].warmHit
	f.e.mu.Unlock()
	if !hit.Equal(now) {
		t.Fatalf("prewarm hit at %v not recorded (%v)", now, hit)
	}
}

// A prewarm hit after the last accepted step keeps the cache warm for the
// rebase decision.
func TestPrewarmHitKeepsTheCacheWarm(t *testing.T) {
	ctx := context.Background()
	e, id, _ := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	manifest, err := e.Context.LastManifest(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	built := time.Unix(0, manifest.BuiltNS)
	config := Config{CacheRetention: "short"}
	if cold, err := e.residentCacheCold(ctx, id, config, built.Add(4*time.Minute)); err != nil || cold {
		t.Fatalf("cold %v within the window (%v)", cold, err)
	}
	if cold, _ := e.residentCacheCold(ctx, id, config, built.Add(6*time.Minute)); !cold {
		t.Fatal("warm after the window")
	}
	e.mu.Lock()
	e.sessions[id].warmHit = built.Add(3 * time.Minute)
	e.mu.Unlock()
	if cold, _ := e.residentCacheCold(ctx, id, config, built.Add(6*time.Minute)); cold {
		t.Fatal("a prewarm hit did not keep the cache warm")
	}
	if cold, _ := e.residentCacheCold(ctx, id, Config{CacheRetention: "long"}, built.Add(50*time.Minute)); cold {
		t.Fatal("long retention expired early")
	}
}

// The row of a burst of idle commits, as a reflection run makes, stays out of
// Chat and leaves the local-reply mark that raises unread.
func TestIdleCommitBurstRowStaysOutOfChat(t *testing.T) {
	ctx := context.Background()
	e, id, _ := residentMemoryEngine(t, answer)
	if _, err := e.Respond(ctx, id, "first"); err != nil {
		t.Fatal(err)
	}
	chat, _, _, err := e.Store.ResidentChat(ctx, id, store.ResidentChatCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	final, action, err := e.Store.ResidentLocalReply(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	other, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 8 {
		foreignWrite(t, e, other, "notes/lesson.md", strings.Repeat("A lesson line.\n", 20)+strings.Repeat("Added.\n", i+1))
	}
	tell(t, e, id)
	if rows := memoryRows(t, e, id); len(rows) != 1 {
		t.Fatalf("%d rows", len(rows))
	}
	after, _, _, err := e.Store.ResidentChat(ctx, id, store.ResidentChatCursor{}, 100)
	if err != nil || len(after) != len(chat) {
		t.Fatalf("Chat grew from %d to %d entries (%v)", len(chat), len(after), err)
	}
	if f, a, err := e.Store.ResidentLocalReply(ctx, id); err != nil || f != final || a != action {
		t.Fatalf("local-reply mark moved: %d/%d -> %d/%d (%v)", final, action, f, a, err)
	}
}
