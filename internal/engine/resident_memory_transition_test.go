package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type memoryTransitionStep struct {
	req          provider.Request
	postCursor   contextmanager.MemoryCursor
	postManifest contextmanager.Manifest
}

type foldTransitionFixture struct {
	e       *Engine
	id      string
	baseRev string
	writer  string
}

func defaultFoldTransitionSettings() store.ResidentSettings {
	return store.ResidentSettings{
		BudgetTokens:  8000,
		TailTokens:    400,
		SegmentTokens: 3000,
		FoldTokens:    500,
	}
}

func newFoldTransitionFixture(t *testing.T, staleVal string, settings store.ResidentSettings, handle func(ctx context.Context, r provider.Request) (provider.Result, error)) foldTransitionFixture {
	t.Helper()
	ctx := context.Background()
	e, _ := reviewEngine(t, reviewProvider(handle))
	memoryTestSetup(t, e)
	if err := e.Memory.Write(ctx, "facts.md", "# Facts\n\n"+staleVal+"\n", "seed facts"); err != nil {
		t.Fatal(err)
	}
	baseRev := head(t, e)
	id := "resident-fold-transition"
	if err := e.Store.CreateResidentWithState(ctx, id, "test/resident", json.RawMessage(`{}`), settings); err != nil {
		t.Fatal(err)
	}
	writer, err := e.Store.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return foldTransitionFixture{e: e, id: id, baseRev: baseRev, writer: writer}
}

func (f foldTransitionFixture) driveUntilSwallowed(t *testing.T, rowID int64, run func(text string) int) int {
	t.Helper()
	for i := 1; i <= 25; i++ {
		idx := run(fmt.Sprintf("filler-%d %s", i, strings.Repeat("b", 2400)))
		_, m := accepted(t, f.e, f.id)
		if rowID <= m.SummaryThrough && !slices.Contains(m.HistoryIDs, rowID) {
			return idx
		}
	}
	t.Fatalf("did not reach a fold swallowing [m%d]", rowID)
	return -1
}

const wantRestatementPrefix = "[host memory-update] Restatement of current memory state (not a new edit; this message's timestamp is when it was restated, not when the edits happened)."

func authorGuardFoldReply(r provider.Request) (provider.Result, error) {
	if !strings.Contains(r.System, "If a memory change mattered, mention what changed and when.") {
		return provider.Result{}, fmt.Errorf("fold system prompt missing memory-change guidance")
	}
	if strings.Contains(r.System, "note which paths changed") {
		return provider.Result{}, fmt.Errorf("fold system prompt still contains old path-only restriction")
	}
	return provider.Result{Text: "Earlier routine turns; noted that facts.md changed.", ServedModel: "fake/fold-writer"}, nil
}

func inspectMemoryRequest(req provider.Request, staleVal, latestVal string) (staleSys, latestSys, latestMsg, cumulativeMsg, foldMsg bool) {
	staleSys = strings.Contains(req.System, staleVal)
	latestSys = strings.Contains(req.System, latestVal)
	for _, m := range req.Messages {
		if latestVal != "" && strings.Contains(m.Text, latestVal) {
			latestMsg = true
		}
		if strings.Contains(m.Text, "[host memory-update]") && strings.Contains(m.Text, "replaces earlier memory-update messages") {
			cumulativeMsg = true
		}
		if m.Role == "user" && strings.HasPrefix(m.Text, "[host memory]") {
			foldMsg = true
		}
	}
	return
}

// TestResidentFoldTransitionIncludesCumulativeMemoryUpdate verifies that on the
// first provider request whose newly chosen fold swallows a live
// [host memory-update] row, the request keeps the pinned system snapshot and
// includes the cumulative restatement without waiting another turn.
func TestResidentFoldTransitionIncludesCumulativeMemoryUpdate(t *testing.T) {
	const (
		staleVal  = "COLOR=OLD-BLUE-111"
		latestVal = "COLOR=NEW-AMBER-999"
	)
	ctx := context.Background()

	var (
		steps     []memoryTransitionStep
		foldCalls int
	)
	f := newFoldTransitionFixture(t, staleVal, defaultFoldTransitionSettings(), func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			foldCalls++
			return authorGuardFoldReply(r)
		}
		steps = append(steps, memoryTransitionStep{req: r})
		return provider.Result{Text: "ok"}, nil
	})

	runTurn := func(text string) int {
		before := len(steps)
		if _, err := f.e.Respond(ctx, f.id, text); err != nil {
			t.Fatalf("Respond failed: %v", err)
		}
		if len(steps) != before+1 {
			t.Fatalf("expected 1 foreground request, got %d", len(steps)-before)
		}
		idx := len(steps) - 1
		steps[idx].postCursor = memoryCursor(t, f.e, f.id)
		_, steps[idx].postManifest = accepted(t, f.e, f.id)
		return idx
	}

	runTurn("opening " + strings.Repeat("a", 1200))
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+latestVal+"\n")
	tell(t, f.e, f.id)
	initialRows := memoryRows(t, f.e, f.id)
	if strings.Contains(initialRows[0].Text, "Restatement of current memory state") {
		t.Fatalf("incremental memory-update row must stay distinct from restatements: %q", initialRows[0].Text)
	}
	liveRowID := initialRows[0].ID

	transitionIdx := f.driveUntilSwallowed(t, liveRowID, runTurn)
	nextIdx := runTurn("next neutral check")
	beforeIdx := transitionIdx - 1

	for _, idx := range []int{beforeIdx, transitionIdx, nextIdx} {
		if steps[idx].postCursor.Base != f.baseRev {
			t.Fatalf("unexpected rebase at step %d: base=%s want %s", idx, steps[idx].postCursor.Base, f.baseRev)
		}
		if steps[idx].req.System != steps[beforeIdx].req.System {
			t.Fatalf("system prompt changed at step %d", idx)
		}
	}

	staleSys, latestSys, latestMsg, cumulativeMsg, foldMsg := inspectMemoryRequest(steps[transitionIdx].req, staleVal, latestVal)
	if !foldMsg || !staleSys || latestSys || !latestMsg || !cumulativeMsg {
		t.Fatalf("transition request missing cumulative row: fold=%v staleSys=%v latestSys=%v latestMsg=%v cumulativeMsg=%v",
			foldMsg, staleSys, latestSys, latestMsg, cumulativeMsg)
	}
	if foldCalls != 1 {
		t.Fatalf("expected 1 fold writer call (rebuild must reuse stored fold), got %d", foldCalls)
	}
	rows := memoryRows(t, f.e, f.id)
	if len(rows) != 2 {
		t.Fatalf("expected exactly 2 memory-update rows (initial + cumulative), got %d", len(rows))
	}
	if !strings.HasPrefix(rows[1].Text, wantRestatementPrefix+" All changes since the snapshot") {
		t.Fatalf("cumulative row missing restatement header: %q", rows[1].Text)
	}
	_, _, nLatestMsg, nCumulativeMsg, nFoldMsg := inspectMemoryRequest(steps[nextIdx].req, staleVal, latestVal)
	if !nFoldMsg || !nLatestMsg || !nCumulativeMsg {
		t.Fatalf("next request missing fold or cumulative row: fold=%v latestMsg=%v cumulativeMsg=%v", nFoldMsg, nLatestMsg, nCumulativeMsg)
	}

	// A later fold swallowing the first cumulative row still emits a restatement
	// of current state (not a new edit) and keeps the pinned snapshot.
	secondTransitionIdx := f.driveUntilSwallowed(t, rows[1].ID, runTurn)
	if steps[secondTransitionIdx].req.System != steps[beforeIdx].req.System {
		t.Fatalf("system prompt changed on repeated fold transition")
	}
	rowsAfterSecond := memoryRows(t, f.e, f.id)
	if len(rowsAfterSecond) != 3 {
		t.Fatalf("expected 3 memory-update rows after repeated fold, got %d", len(rowsAfterSecond))
	}
	if !strings.HasPrefix(rowsAfterSecond[2].Text, wantRestatementPrefix+" All changes since the snapshot") {
		t.Fatalf("repeated cumulative row missing restatement header: %q", rowsAfterSecond[2].Text)
	}
	_, _, sLatestMsg, sCumulativeMsg, sFoldMsg := inspectMemoryRequest(steps[secondTransitionIdx].req, staleVal, latestVal)
	if !sFoldMsg || !sLatestMsg || !sCumulativeMsg {
		t.Fatalf("repeated transition request missing cumulative restatement: fold=%v latestMsg=%v cumulativeMsg=%v", sFoldMsg, sLatestMsg, sCumulativeMsg)
	}
}

// TestResidentOverflowFoldTransitionIncludesCumulativeMemoryUpdate verifies
// that BuildOverflowStep also restates swallowed live memory updates on the
// overflow retry request without bypassing rejectedTokens.
func TestResidentOverflowFoldTransitionIncludesCumulativeMemoryUpdate(t *testing.T) {
	const (
		staleVal  = "COLOR=OLD-BLUE-111"
		latestVal = "COLOR=NEW-AMBER-999"
	)
	ctx := context.Background()

	var (
		steps        []provider.Request
		triggerOver  bool
		overflowSent bool
	)
	settings := store.ResidentSettings{
		BudgetTokens:  20000,
		TailTokens:    400,
		SegmentTokens: 3000,
		FoldTokens:    500,
	}
	f := newFoldTransitionFixture(t, staleVal, settings, func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return authorGuardFoldReply(r)
		}
		steps = append(steps, r)
		if triggerOver && !overflowSent {
			overflowSent = true
			return provider.Result{}, provider.ErrRequestTooLarge
		}
		return provider.Result{Text: "ok"}, nil
	})

	if _, err := f.e.Respond(ctx, f.id, "opening "+strings.Repeat("a", 1200)); err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+latestVal+"\n")
	tell(t, f.e, f.id)
	liveRowID := memoryRows(t, f.e, f.id)[0].ID

	for i := 1; i <= 6; i++ {
		if _, err := f.e.Respond(ctx, f.id, fmt.Sprintf("pad-%d %s", i, strings.Repeat("c", 2400))); err != nil {
			t.Fatal(err)
		}
	}
	if _, m := accepted(t, f.e, f.id); m.SummaryThrough != 0 {
		t.Fatalf("expected no fold before overflow trigger, got SummaryThrough=%d", m.SummaryThrough)
	}

	triggerOver = true
	beforeReqs := len(steps)
	if _, err := f.e.Respond(ctx, f.id, "overflow turn"); err != nil {
		t.Fatalf("overflow turn failed: %v", err)
	}
	if len(steps) != beforeReqs+2 {
		t.Fatalf("expected 2 foreground requests (rejected + overflow retry), got %d", len(steps)-beforeReqs)
	}
	retryReq := steps[len(steps)-1]
	_, postManifest := accepted(t, f.e, f.id)
	if !(liveRowID <= postManifest.SummaryThrough && !slices.Contains(postManifest.HistoryIDs, liveRowID)) {
		t.Fatalf("expected overflow fold to swallow [m%d], got SummaryThrough=%d HistoryIDs=%v", liveRowID, postManifest.SummaryThrough, postManifest.HistoryIDs)
	}
	if memoryCursor(t, f.e, f.id).Base != f.baseRev {
		t.Fatalf("unexpected rebase on overflow transition")
	}
	staleSys, latestSys, latestMsg, cumulativeMsg, foldMsg := inspectMemoryRequest(retryReq, staleVal, latestVal)
	if !foldMsg || !staleSys || latestSys || !latestMsg || !cumulativeMsg {
		t.Fatalf("overflow retry missing cumulative row: fold=%v staleSys=%v latestSys=%v latestMsg=%v cumulativeMsg=%v",
			foldMsg, staleSys, latestSys, latestMsg, cumulativeMsg)
	}

	if _, err := f.e.Respond(ctx, f.id, "after overflow"); err != nil {
		t.Fatal(err)
	}
	if rows := memoryRows(t, f.e, f.id); len(rows) != 2 {
		t.Fatalf("expected 2 memory-update rows after overflow + next turn, got %d", len(rows))
	}
}

// TestResidentFoldTransitionFailsClosedWhenCumulativeRowCannotFit verifies
// bounded termination and no silent stale request when the cumulative row
// cannot fit within the overflow retry budget.
func TestResidentFoldTransitionFailsClosedWhenCumulativeRowCannotFit(t *testing.T) {
	const staleVal = "COLOR=OLD-BLUE-111"
	latestVal := "COLOR=LARGE-" + strings.Repeat("Z", 9000)
	ctx := context.Background()

	var (
		foregroundReqs int
		triggerOver    bool
	)
	settings := store.ResidentSettings{
		BudgetTokens:  20000,
		TailTokens:    200,
		SegmentTokens: 800,
		FoldTokens:    400,
	}
	f := newFoldTransitionFixture(t, staleVal, settings, func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return authorGuardFoldReply(r)
		}
		foregroundReqs++
		if triggerOver {
			return provider.Result{}, provider.ErrRequestTooLarge
		}
		return provider.Result{Text: "ok"}, nil
	})

	if _, err := f.e.Respond(ctx, f.id, "opening "+strings.Repeat("a", 1200)); err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\nCOLOR=MID-222\n")
	tell(t, f.e, f.id)
	// Own write is path-only incrementally, so the cumulative restatement is much larger.
	args, _ := json.Marshal(map[string]string{"path": "big.md", "content": latestVal, "message": "add big.md"})
	if _, err := f.e.capability(ctx, f.id, "memory.write", args); err != nil {
		t.Fatal(err)
	}
	if _, err := f.e.Respond(ctx, f.id, "short pad "+strings.Repeat("x", 1200)); err != nil {
		t.Fatal(err)
	}
	rowsBefore := len(memoryRows(t, f.e, f.id))

	triggerOver = true
	beforeReqs := foregroundReqs
	_, err := f.e.Respond(ctx, f.id, "overflow cannot fit")
	if !errors.Is(err, contextmanager.ErrBudget) {
		t.Fatalf("expected ErrBudget when cumulative row cannot fit overflow retry, got %v", err)
	}
	if foregroundReqs != beforeReqs+1 {
		t.Fatalf("expected exactly 1 foreground request (no stale retry), got %d", foregroundReqs-beforeReqs)
	}
	if rows := memoryRows(t, f.e, f.id); len(rows) != rowsBefore+1 {
		t.Fatalf("expected 1 durable cumulative row appended, got %d (before=%d)", len(rows), rowsBefore)
	}
}

// TestResidentFoldTransitionDurableNoDuplicateAfterProviderFailure verifies
// that if the provider fails on the transition step after the cumulative row is
// durably appended, the next run reuses it without duplicating or replaying.
func TestResidentFoldTransitionDurableNoDuplicateAfterProviderFailure(t *testing.T) {
	const (
		staleVal  = "COLOR=OLD-BLUE-111"
		latestVal = "COLOR=NEW-AMBER-999"
	)
	ctx := context.Background()

	var (
		steps      []provider.Request
		failOnce   bool
		failedOnce bool
		foldSeen   bool
	)
	f := newFoldTransitionFixture(t, staleVal, defaultFoldTransitionSettings(), func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			foldSeen = true
			return authorGuardFoldReply(r)
		}
		steps = append(steps, r)
		if foldSeen && failOnce && !failedOnce {
			failedOnce = true
			return provider.Result{}, errors.New("transient provider error")
		}
		return provider.Result{Text: "ok"}, nil
	})

	if _, err := f.e.Respond(ctx, f.id, "opening "+strings.Repeat("a", 1200)); err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+latestVal+"\n")
	tell(t, f.e, f.id)

	failOnce = true
	failedTurn := false
	for i := 1; i <= 25; i++ {
		if _, err := f.e.Respond(ctx, f.id, fmt.Sprintf("filler-%d %s", i, strings.Repeat("b", 2400))); err != nil {
			failedTurn = true
			break
		}
	}
	if !failedTurn {
		t.Fatalf("expected transition turn to hit injected provider failure")
	}
	_, _, latestMsg, cumulativeMsg, foldMsg := inspectMemoryRequest(steps[len(steps)-1], staleVal, latestVal)
	if !foldMsg || !latestMsg || !cumulativeMsg {
		t.Fatalf("failed transition request missing cumulative row: fold=%v latestMsg=%v cumulativeMsg=%v", foldMsg, latestMsg, cumulativeMsg)
	}
	if rows := memoryRows(t, f.e, f.id); len(rows) != 2 {
		t.Fatalf("expected 2 durable memory-update rows after provider failure, got %d", len(rows))
	}

	if _, err := f.e.Respond(ctx, f.id, "retry turn"); err != nil {
		t.Fatalf("retry turn failed: %v", err)
	}
	if rows := memoryRows(t, f.e, f.id); len(rows) != 2 {
		t.Fatalf("expected still 2 memory-update rows after retry (no duplicate), got %d", len(rows))
	}
	_, _, rLatestMsg, rCumulativeMsg, rFoldMsg := inspectMemoryRequest(steps[len(steps)-1], staleVal, latestVal)
	if !rFoldMsg || !rLatestMsg || !rCumulativeMsg {
		t.Fatalf("retry request missing fold or cumulative row: fold=%v latestMsg=%v cumulativeMsg=%v", rFoldMsg, rLatestMsg, rCumulativeMsg)
	}
}

// TestResidentFoldTransitionOffStaysReadOnly verifies that when the Resident is
// Off, reconcileBuiltMemory writes nothing and returns ErrResidentOff.
func TestResidentFoldTransitionOffStaysReadOnly(t *testing.T) {
	const (
		staleVal  = "COLOR=OLD-BLUE-111"
		latestVal = "COLOR=NEW-AMBER-999"
	)
	ctx := context.Background()

	f := newFoldTransitionFixture(t, staleVal, defaultFoldTransitionSettings(), func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return authorGuardFoldReply(r)
		}
		return provider.Result{Text: "ok"}, nil
	})

	if _, err := f.e.Respond(ctx, f.id, "opening "+strings.Repeat("a", 1200)); err != nil {
		t.Fatal(err)
	}
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+latestVal+"\n")
	tell(t, f.e, f.id)
	cursorBefore := memoryCursor(t, f.e, f.id)
	liveRowID := cursorBefore.Live[0]

	if err := f.e.Store.TransitionResident(ctx, f.id, 1, store.ResidentOn, store.ResidentStopping); err != nil {
		t.Fatal(err)
	}
	if err := f.e.Store.TransitionResident(ctx, f.id, 1, store.ResidentStopping, store.ResidentOff); err != nil {
		t.Fatal(err)
	}

	swallowingAssembly := contextmanager.Assembly{
		Manifest: contextmanager.Manifest{
			SummaryThrough: liveRowID,
			HistoryIDs:     []int64{liveRowID + 1},
			MemoryBase:     cursorBefore.Base,
		},
		Notes: cursorBefore.Notes,
	}
	rebuild, err := f.e.reconcileBuiltMemory(ctx, f.id, "run-1", 1, swallowingAssembly, true)
	if rebuild || !errors.Is(err, ErrResidentOff) {
		t.Fatalf("expected (false, ErrResidentOff) when Resident is Off, got (%v, %v)", rebuild, err)
	}
	if rows := memoryRows(t, f.e, f.id); len(rows) != 1 {
		t.Fatalf("Off must stay read-only: expected 1 memory-update row, got %d", len(rows))
	}
	if got := memoryCursor(t, f.e, f.id); !slices.Equal(got.Live, cursorBefore.Live) || got.Seen != cursorBefore.Seen {
		t.Fatalf("Off must stay read-only: cursor mutated from %+v to %+v", cursorBefore, got)
	}
}

// TestResidentFoldTransitionPartialRevertSupersedesOpeningEdit verifies that
// when an edit to B stays raw in the protected opening window while a later
// revert back to pinned A is swallowed by a fold, the transition request
// includes a tracked superseding reset row so the stale B row is not left
// unopposed.
func TestResidentFoldTransitionPartialRevertSupersedesOpeningEdit(t *testing.T) {
	const (
		baseVal  = "COLOR=BASE-A"
		staleVal = "COLOR=STALE-B"
	)
	ctx := context.Background()

	var steps []provider.Request
	f := newFoldTransitionFixture(t, baseVal, defaultFoldTransitionSettings(), func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return authorGuardFoldReply(r)
		}
		steps = append(steps, r)
		return provider.Result{Text: "ok"}, nil
	})
	runTurn := func(text string) int {
		if _, err := f.e.Respond(ctx, f.id, text); err != nil {
			t.Fatalf("Respond failed: %v", err)
		}
		return len(steps) - 1
	}

	// Short opening turn so the edit row [m3] stays inside the protected opening window.
	runTurn("hi")
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+staleVal+"\n")
	tell(t, f.e, f.id)
	editRowID := memoryRows(t, f.e, f.id)[0].ID

	// Move past the opening window, then revert facts.md back to baseVal.
	runTurn("leave-opening " + strings.Repeat("a", 1200))
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+baseVal+"\n")
	tell(t, f.e, f.id)
	rows := memoryRows(t, f.e, f.id)
	if len(rows) != 2 {
		t.Fatalf("expected 2 initial live rows (edit + revert), got %d", len(rows))
	}
	revertRowID := rows[1].ID

	transitionIdx := f.driveUntilSwallowed(t, revertRowID, runTurn)
	_, postManifest := accepted(t, f.e, f.id)
	if !slices.Contains(postManifest.HistoryIDs, editRowID) {
		t.Fatalf("expected opening edit [m%d] to remain raw while revert [m%d] folded; HistoryIDs=%v SummaryThrough=%d",
			editRowID, revertRowID, postManifest.HistoryIDs, postManifest.SummaryThrough)
	}

	req := steps[transitionIdx]
	var sawStaleEdit, sawSupersedingReset bool
	for _, m := range req.Messages {
		if strings.Contains(m.Text, staleVal) {
			sawStaleEdit = true
		}
		if strings.HasPrefix(m.Text, wantRestatementPrefix+" Committed memory and session notes match the snapshot") &&
			strings.Contains(m.Text, "replaces earlier memory-update messages") {
			sawSupersedingReset = true
		}
	}
	if !sawStaleEdit {
		t.Fatalf("fixture sanity: expected stale opening edit %q visible in transition request", staleVal)
	}
	if !sawSupersedingReset {
		t.Fatalf("transition request left stale opening edit unopposed without superseding reset row")
	}

	// Reset row must be tracked in cursor.Live and not duplicated on the next turn.
	resetRows := memoryRows(t, f.e, f.id)
	if len(resetRows) != 3 {
		t.Fatalf("expected 3 memory-update rows (edit + revert + reset), got %d", len(resetRows))
	}
	if c := memoryCursor(t, f.e, f.id); !slices.Equal(c.Live, []int64{resetRows[2].ID}) {
		t.Fatalf("expected cursor.Live to track reset row [%d], got %v", resetRows[2].ID, c.Live)
	}
	runTurn("after reset")
	if rows := memoryRows(t, f.e, f.id); len(rows) != 3 {
		t.Fatalf("expected no duplicate reset row on next turn, got %d rows", len(rows))
	}
}

// TestResidentFoldTransitionPartialRevertWithUnrelatedChange verifies that when
// an opening edit to facts.md is later reverted alongside an unrelated change
// to other.md, folding the middle row emits one cumulative row that supersedes
// the opening edit and reports only the remaining net change (other.md).
func TestResidentFoldTransitionPartialRevertWithUnrelatedChange(t *testing.T) {
	const (
		baseVal  = "COLOR=BASE-A"
		staleVal = "COLOR=STALE-B"
		otherVal = "OTHER=NEW-Y"
	)
	ctx := context.Background()

	var steps []provider.Request
	f := newFoldTransitionFixture(t, baseVal, defaultFoldTransitionSettings(), func(_ context.Context, r provider.Request) (provider.Result, error) {
		if r.Purpose == "summary" {
			return authorGuardFoldReply(r)
		}
		steps = append(steps, r)
		return provider.Result{Text: "ok"}, nil
	})
	runTurn := func(text string) int {
		if _, err := f.e.Respond(ctx, f.id, text); err != nil {
			t.Fatalf("Respond failed: %v", err)
		}
		return len(steps) - 1
	}

	runTurn("hi")
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+staleVal+"\n")
	tell(t, f.e, f.id)
	editRowID := memoryRows(t, f.e, f.id)[0].ID

	runTurn("leave-opening " + strings.Repeat("a", 1200))
	foreignWrite(t, f.e, f.writer, "facts.md", "# Facts\n\n"+baseVal+"\n")
	foreignWrite(t, f.e, f.writer, "other.md", "# Other\n\n"+otherVal+"\n")
	tell(t, f.e, f.id)
	rows := memoryRows(t, f.e, f.id)
	revertRowID := rows[1].ID

	transitionIdx := f.driveUntilSwallowed(t, revertRowID, runTurn)
	_, postManifest := accepted(t, f.e, f.id)
	if !slices.Contains(postManifest.HistoryIDs, editRowID) {
		t.Fatalf("expected opening edit [m%d] to remain raw while revert [m%d] folded", editRowID, revertRowID)
	}

	req := steps[transitionIdx]
	var sawCumulative bool
	for _, m := range req.Messages {
		if strings.Contains(m.Text, "[host memory-update]") &&
			strings.Contains(m.Text, "All changes since the snapshot") &&
			strings.Contains(m.Text, "replaces earlier memory-update messages") &&
			strings.Contains(m.Text, otherVal) &&
			!strings.Contains(m.Text, "facts.md") {
			sawCumulative = true
		}
	}
	if !sawCumulative {
		t.Fatalf("transition request missing cumulative row superseding opening edit with only net change other.md")
	}
}
