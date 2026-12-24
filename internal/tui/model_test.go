package tui

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const driveWait = 3 * time.Second

var update = flag.Bool("update", false, "rewrite golden files")

const (
	localID = "c0ffee00000000000000000000000001"
	slackID = "5a5a0000000000000000000000000002"
	runID   = "a11ce000000000000000000000000010"
)

// drive feeds cmds and every message they produce back into m, like the
// Bubble Tea loop. Tests never start ticks and leave the event subscription
// channel nil, so a command still blocked after driveWait is one of those.
func drive(m *Model, cmds ...tea.Cmd) {
	queue := append([]tea.Cmd(nil), cmds...)
	for len(queue) > 0 {
		cmd := queue[0]
		queue = queue[1:]
		if cmd == nil {
			continue
		}
		done := make(chan tea.Msg, 1)
		go func() { done <- cmd() }()
		var msg tea.Msg
		select {
		case msg = <-done:
		case <-time.After(driveWait):
		}
		switch msg := msg.(type) {
		case nil, tickMsg: // a tick only comes back from tick(); tests send ticks explicitly
		case tea.BatchMsg:
			queue = append(queue, msg...)
		default:
			_, next := m.Update(msg)
			queue = append(queue, next)
		}
	}
}

func press(m *Model, names ...string) {
	for _, name := range names {
		_, cmd := m.Update(keyMsg(name))
		drive(m, cmd)
	}
}

func keyMsg(name string) tea.KeyMsg {
	types := map[string]tea.KeyType{
		"enter": tea.KeyEnter, "tab": tea.KeyTab, "shift+tab": tea.KeyShiftTab, "esc": tea.KeyEsc,
		"ctrl+f": tea.KeyCtrlF, "ctrl+x": tea.KeyCtrlX, "ctrl+c": tea.KeyCtrlC, "ctrl+j": tea.KeyCtrlJ,
		"up": tea.KeyUp, "down": tea.KeyDown, "backspace": tea.KeyBackspace,
	}
	if name == "alt+enter" {
		return tea.KeyMsg{Type: tea.KeyEnter, Alt: true}
	}
	if t, ok := types[name]; ok {
		return tea.KeyMsg{Type: t}
	}
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(name)}
}

func typeText(m *Model, text string, paste bool) {
	_, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(text), Paste: paste})
	drive(m, cmd)
}

func deliver(m *Model, u localclient.Update) {
	drive(m, func() tea.Msg { return updateMsg{update: u, open: true} })
}

func event(kind, conv string, payload string) localclient.Update {
	return localclient.Update{Event: &localapi.Event{Seq: 1300, Cursor: "d1a5e7c0ffee4b2a:1300", ConversationID: conv, Kind: kind, Payload: []byte(payload)}}
}

func newTestModel(t *testing.T) (*Model, *fakeClient) {
	t.Helper()
	f := newFake(t)
	m := New(context.Background(), f, "/home/owner/.stead-test-home")
	m.now = func() time.Time { return time.Date(2026, 11, 26, 10, 2, 30, 0, time.UTC) }
	m.loc = time.UTC
	ids := 0
	m.newID = func() string { ids++; return fmt.Sprintf("tui-test-%04d", ids) }
	m.width, m.height = 100, 30
	deliver(m, localclient.Update{State: localclient.StateConnected})
	return m, f
}

func screen(m *Model) string { return ansi.Strip(m.View()) }

func openLocalComposer(t *testing.T, m *Model) {
	t.Helper()
	if m.open != localID {
		t.Fatalf("open = %q, want the first local conversation", m.open)
	}
	press(m, "enter")
	if m.focus != paneComposer {
		t.Fatalf("focus = %v, want composer", m.focus)
	}
}

func TestInitialLoadOpensFirstLocalConversation(t *testing.T) {
	m, f := newTestModel(t)
	if m.info == nil || len(m.roots) != 3 || m.snap == nil {
		t.Fatalf("info=%v roots=%d snap=%v", m.info != nil, len(m.roots), m.snap != nil)
	}
	if got := len(m.rows()); got != 6 {
		t.Fatalf("rows = %d", got)
	}
	if m.row != 5 || !m.follow {
		t.Fatalf("cursor row=%d follow=%v, want the newest row", m.row, m.follow)
	}
	if f.count("submit")+f.count("stop")+f.count("create") != 0 {
		t.Fatal("loading must not send commands")
	}
}

func TestSteerWhileRunningKeepsUnicodeAndPaste(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	typeText(m, "Hello, agent 👋 ", false)
	typeText(m, "line 1\nline 2 — hedgehog 🦔", true)
	press(m, "enter")
	if len(f.submits) != 1 {
		t.Fatalf("submits = %d", len(f.submits))
	}
	got := f.submits[0]
	want := "Hello, agent 👋 line 1\nline 2 — hedgehog 🦔"
	if got.text != want || got.mode != localapi.ModeSteer || got.conversation != localID || got.requestID != "tui-test-0001" {
		t.Fatalf("submit = %+v", got)
	}
	if m.composer.Value() != "" {
		t.Fatalf("composer not cleared: %q", m.composer.Value())
	}
	if !strings.Contains(screen(m), "next safe point") {
		t.Fatalf("pending steer not shown:\n%s", screen(m))
	}
	// The matching history row replaces the pending line.
	f.mu.Lock()
	s := f.snapshots[localID]
	s.Rows = append(s.Rows, localapi.Row{
		ID: 120, Kind: localapi.RowUser, Text: &localapi.BoundedText{Text: want, Bytes: len(want)},
		Source: &localapi.Source{Kind: "owner", Via: "local", RequestID: got.requestID},
	})
	f.snapshots[localID] = s
	f.mu.Unlock()
	deliver(m, event(localapi.EventMessageAppended, localID, `{"id":120,"role":"user"}`))
	if len(m.pending) != 0 {
		t.Fatalf("pending = %d after transcript shows the input", len(m.pending))
	}
}

func TestNewlineKeysAndFollowUp(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	typeText(m, "a", false)
	press(m, "alt+enter")
	typeText(m, "b", false)
	press(m, "ctrl+j")
	typeText(m, "c", false)
	press(m, "ctrl+f")
	if len(f.submits) != 1 || f.submits[0].text != "a\nb\nc" || f.submits[0].mode != localapi.ModeFollowUp {
		t.Fatalf("submits = %+v", f.submits)
	}
	// Command keys are plain text inside the composer.
	typeText(m, "q", false)
	typeText(m, "j", false)
	if m.composer.Value() != "qj" {
		t.Fatalf("composer = %q", m.composer.Value())
	}
}

func TestIdleConversationSubmitsFollowUp(t *testing.T) {
	m, f := newTestModel(t)
	s := f.snapshots[localID]
	s.Conversation.Active = false
	s.Conversation.LastRun = &localapi.RunState{ID: runID, Status: "completed"}
	f.snapshots[localID] = s
	drive(m, m.fetch(keySnapshot))
	openLocalComposer(t, m)
	typeText(m, "next", false)
	press(m, "enter")
	if len(f.submits) != 1 || f.submits[0].mode != localapi.ModeFollowUp {
		t.Fatalf("submits = %+v", f.submits)
	}
}

func TestSlackConversationIsWritableLocally(t *testing.T) {
	m, f := newTestModel(t)
	s := f.snapshots[slackID]
	s.Conversation.Active = true
	s.Conversation.LastRun = &localapi.RunState{ID: "slackrun", Status: "running"}
	f.snapshots[slackID] = s
	press(m, "G")
	if m.open != slackID {
		t.Fatalf("open = %q", m.open)
	}
	if !strings.Contains(screen(m), labelSlackLocal) {
		t.Fatalf("Slack hint missing:\n%s", screen(m))
	}
	press(m, "enter")
	if m.focus != paneComposer {
		t.Fatalf("focus = %v, want composer", m.focus)
	}
	typeText(m, "hello", false)
	press(m, "enter")
	// A running Slack turn is never steered from here.
	if len(f.submits) != 1 || f.submits[0].conversation != slackID || f.submits[0].text != "hello" || f.submits[0].mode != localapi.ModeFollowUp {
		t.Fatalf("submits = %+v", f.submits)
	}
}

func TestSnapshotConfirmsOnlyMatchingSubmissions(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	for _, work := range []string{"work-1", "work-2"} {
		f.receipt = localapi.Receipt{Status: localapi.ReceiptAccepted, WorkID: work}
		typeText(m, "yes", false)
		press(m, "enter")
	}
	if len(f.submits) != 2 {
		t.Fatalf("submits = %+v", f.submits)
	}
	first, second := f.submits[0].requestID, f.submits[1].requestID
	snap := *m.snap
	appendInput := func(source *localapi.Source, text string) {
		snap.Rows = append(snap.Rows, localapi.Row{ID: snap.Rows[len(snap.Rows)-1].ID + 1, Kind: localapi.RowUser, Source: source, Text: &localapi.BoundedText{Text: text}})
	}
	appendInput(nil, "yes")
	appendInput(&localapi.Source{Kind: "owner", RequestID: "another-client"}, "yes")
	m.applySnapshot(snap)
	if !reflect.DeepEqual(m.order, []string{first, second}) {
		t.Fatalf("unrelated rows changed pending order: %v", m.order)
	}
	appendInput(&localapi.Source{Kind: "owner", RequestID: first}, "yes")
	m.applySnapshot(snap)
	if !reflect.DeepEqual(m.order, []string{second}) || m.pending[first] != nil || m.pending[second] == nil {
		t.Fatalf("after first input: %v, %v", m.order, m.pending)
	}
	appendInput(&localapi.Source{Kind: "owner", WorkID: "work-2"}, "yes (with a host note)")
	m.applySnapshot(snap)
	if len(m.order) != 0 || len(m.pending) != 0 {
		t.Fatalf("both inputs recorded: %v, %v", m.order, m.pending)
	}
}

func TestLostAckIsLookedUpNeverResent(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.commandErr = errTransport
	typeText(m, "important", false)
	press(m, "enter")
	if p := m.pending["tui-test-0001"]; p == nil || p.state != pendingUnknown {
		t.Fatalf("pending = %+v", p)
	}
	deliver(m, localclient.Update{State: localclient.StateReconnecting, Err: errTransport})
	if !strings.Contains(screen(m), labelReconnecting) {
		t.Fatalf("no reconnect banner:\n%s", screen(m))
	}
	f.commandErr = nil
	f.lookup["tui-test-0001"] = localapi.Receipt{RequestID: "tui-test-0001", Status: localapi.ReceiptAccepted, WorkStatus: "pending", Mode: localapi.ModeSteer}
	snapshots := f.count("snapshot")
	deliver(m, localclient.Update{State: localclient.StateConnected})
	for _, s := range f.submits {
		if s.requestID != "tui-test-0001" {
			t.Fatalf("submits = %+v: input was resent under a new request ID", f.submits)
		}
	}
	if last := f.lookups[len(f.lookups)-1]; last != "tui-test-0001" {
		t.Fatalf("lookups = %v", f.lookups)
	}
	if p := m.pending["tui-test-0001"]; p == nil || p.state != pendingAccepted {
		t.Fatalf("pending after lookup = %+v", p)
	}
	if f.count("snapshot") <= snapshots {
		t.Fatal("reconnect did not refetch the snapshot")
	}
}

func TestLostAckNeverBoundIsRetriedWithSameID(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.commandErr = errTransport
	typeText(m, "draft", false)
	press(m, "enter")
	f.commandErr = nil
	f.lookupErr = &localclient.Error{Status: 404, Code: localapi.CodeNotFound}
	deliver(m, localclient.Update{State: localclient.StateConnected})
	if len(f.submits) < 2 {
		t.Fatalf("submits = %+v, want a retry", f.submits)
	}
	for _, s := range f.submits {
		if s.requestID != f.submits[0].requestID || s.text != "draft" {
			t.Fatalf("submits = %+v, want retries with the same request ID", f.submits)
		}
	}
	if p := m.pending[f.submits[0].requestID]; p == nil || p.state != pendingAccepted {
		t.Fatalf("pending = %+v", p)
	}
}

func TestPendingReceiptIsResentWithSameIDUntilAdmitted(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.receipt.Status = localapi.ReceiptPending
	typeText(m, "waiting", false)
	press(m, "enter") // POST → pending → lookup after lookupDelay → pending → POST again
	id := "tui-test-0001"
	if p := m.pending[id]; p == nil || p.state != pendingUnknown {
		t.Fatalf("pending = %+v", p)
	}
	if len(f.submits) != 2 || len(f.lookups) != 1 || f.lookups[0] != id {
		t.Fatalf("submits=%+v lookups=%v, want POST, lookup, POST", f.submits, f.lookups)
	}
	if !strings.Contains(screen(m), "awaiting confirmation") {
		t.Fatalf("pending state not shown:\n%s", screen(m))
	}
	// The daemon can admit now: the next reconnect looks up (still pending)
	// and posts the same ID, which is accepted.
	f.receipt.Status = localapi.ReceiptAccepted
	deliver(m, localclient.Update{State: localclient.StateConnected})
	if p := m.pending[id]; p == nil || p.state != pendingAccepted {
		t.Fatalf("after admission pending = %+v", m.pending[id])
	}
	for _, s := range f.submits {
		if s.requestID != id || s.text != "waiting" {
			t.Fatalf("submits = %+v, want only the same request ID", f.submits)
		}
	}
	// Settled: further reconnects and refreshes send nothing.
	posts := len(f.submits)
	deliver(m, localclient.Update{State: localclient.StateConnected})
	m.ticks = reconcileEvery - 1
	_, cmd := m.Update(tickMsg(m.now()))
	drive(m, cmd)
	if len(f.submits) != posts {
		t.Fatalf("settled command was posted again: %+v", f.submits)
	}
}

func TestUnavailableWithUnknownOutcomeKeepsRequestID(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.commandErr = &localclient.Error{Status: 503, Code: localapi.CodeUnavailable, Retryable: true, Details: map[string]string{"outcome": "unknown"}}
	f.lookupErr = errTransport
	typeText(m, "important", false)
	press(m, "enter")
	if p := m.pending["tui-test-0001"]; p == nil || p.state != pendingUnknown {
		t.Fatalf("pending = %+v", p)
	}
	if m.composer.Value() != "" || f.count("submit") != 1 {
		t.Fatalf("composer=%q submits=%d", m.composer.Value(), f.count("submit"))
	}
}

func TestRejectedReceiptRestoresTextAndNextSendUsesNewID(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.commandErr = &localclient.Error{Status: 400, Code: localapi.CodeInvalidRequest, Retryable: true, Details: map[string]string{"receipt_status": "rejected"}}
	typeText(m, "again", false)
	press(m, "enter")
	if m.composer.Value() != "again" || len(m.pending) != 0 {
		t.Fatalf("composer=%q pending=%d", m.composer.Value(), len(m.pending))
	}
	f.commandErr = nil
	press(m, "enter")
	if len(f.submits) != 2 || f.submits[0].requestID == f.submits[1].requestID {
		t.Fatalf("submits = %+v, want a new request ID after rejection", f.submits)
	}
	// A looked-up receipt can also say rejected.
	f.commandErr = errTransport
	typeText(m, "third", false)
	press(m, "enter")
	f.commandErr = nil
	id := f.submits[2].requestID
	f.lookup[id] = localapi.Receipt{RequestID: id, Status: localapi.ReceiptRejected}
	deliver(m, localclient.Update{State: localclient.StateConnected})
	if m.pending[id] != nil || m.composer.Value() != "third" {
		t.Fatalf("pending=%+v composer=%q", m.pending[id], m.composer.Value())
	}
}

func TestSlackStopSendsNoExpectedRun(t *testing.T) {
	m, f := newTestModel(t)
	s := f.snapshots[slackID]
	s.Conversation.Active = true
	s.Conversation.LastRun = &localapi.RunState{ID: "slackrun", Status: "running"}
	f.snapshots[slackID] = s
	press(m, "G")
	press(m, "x", "y")
	if len(f.stops) != 1 || f.stops[0].conversation != slackID || f.stops[0].text != "" {
		t.Fatalf("stops = %+v", f.stops)
	}
}

func TestInvalidateConversationsRefetchesList(t *testing.T) {
	m, f := newTestModel(t)
	before := f.count("conversations")
	deliver(m, event(localapi.EventSnapshotInvalidate, "", `{"sections":["conversations"]}`))
	if f.count("conversations") == before {
		t.Fatal("conversations invalidation did not refetch the list")
	}
}

func TestRejectedSubmitRestoresText(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	f.commandErr = &localclient.Error{Status: 403, Code: localapi.CodeReadOnly, Message: "conversation origin is slack"}
	typeText(m, "text", false)
	press(m, "enter")
	if m.composer.Value() != "text" || len(m.pending) != 0 {
		t.Fatalf("composer=%q pending=%d", m.composer.Value(), len(m.pending))
	}
	if !strings.Contains(m.status, "read-only") {
		t.Fatalf("status = %q", m.status)
	}
}

func TestStopShowsTruthfulScopeAndTargetsRun(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "tab") // detail
	press(m, "x")
	if !m.confirmStop {
		t.Fatalf("no confirmation; status %q", m.status)
	}
	view := screen(m)
	for _, want := range []string{"active run", "queued work", "goal", "non-persistent", "Not affected: persistent shells"} {
		if !strings.Contains(view, want) {
			t.Fatalf("confirmation lacks %q:\n%s", want, view)
		}
	}
	press(m, "y")
	if len(f.stops) != 1 || f.stops[0].text != runID || f.stops[0].conversation != localID {
		t.Fatalf("stops = %+v", f.stops)
	}
	if !strings.Contains(m.status, "queued work") || !strings.Contains(m.status, "goal") {
		t.Fatalf("status = %q", m.status)
	}
}

func TestStaleStopReportsNothingStopped(t *testing.T) {
	m, f := newTestModel(t)
	f.commandErr = &localclient.Error{Status: 409, Code: localapi.CodeStaleTarget}
	press(m, "x", "y")
	if len(f.stops) != 1 || !strings.Contains(m.status, "nothing was stopped") {
		t.Fatalf("stops=%d status=%q", len(f.stops), m.status)
	}
}

func TestStopConfirmationNeverRetargetsANewRun(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "x")
	if !m.confirmStop || m.stopTarget.runID != runID {
		t.Fatalf("confirm=%v target=%+v", m.confirmStop, m.stopTarget)
	}
	// Run A ends and run B starts while the prompt is open.
	s := f.snapshots[localID]
	s.Conversation.LastRun = &localapi.RunState{ID: "b0000000000000000000000000000011", Status: "running"}
	f.snapshots[localID] = s
	deliver(m, event(localapi.EventRunStarted, localID, `{"run_id":"b0000000000000000000000000000011"}`))
	if m.confirmStop || !strings.Contains(m.status, "Run changed") {
		t.Fatalf("confirm=%v status=%q", m.confirmStop, m.status)
	}
	press(m, "y")
	if f.count("stop") != 0 {
		t.Fatalf("stop sent for the new run: %+v", f.stops)
	}
	// Also checked at the key press itself, without a refresh in between.
	press(m, "x")
	m.snap.Conversation.LastRun = &localapi.RunState{ID: "c0000000000000000000000000000012", Status: "running"}
	press(m, "y")
	if f.count("stop") != 0 || !strings.Contains(m.status, "Run changed") {
		t.Fatalf("stops=%+v status=%q", f.stops, m.status)
	}
	// The confirmed stop carries the request ID fixed when the prompt opened.
	press(m, "x")
	id := m.stopTarget.requestID
	press(m, "y")
	if len(f.stops) != 1 || f.stops[0].requestID != id || f.stops[0].text != "c0000000000000000000000000000012" {
		t.Fatalf("stops = %+v, want request %s", f.stops, id)
	}
}

func TestStopCancelledByOtherKey(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "x", "n")
	if f.count("stop") != 0 || m.confirmStop {
		t.Fatal("stop sent without confirmation")
	}
}

func TestEventsRefetchOnlyAffectedConversation(t *testing.T) {
	m, f := newTestModel(t)
	before := f.count("snapshot")
	deliver(m, event(localapi.EventMessageAppended, slackID, `{"id":5,"role":"user"}`))
	if f.count("snapshot") != before {
		t.Fatal("event of another conversation refetched the open snapshot")
	}
	deliver(m, event(localapi.EventToolFinished, localID, `{"run_id":"`+runID+`","call_id":"call_3","tool_name":"python_repl","status":"ok"}`))
	if f.count("snapshot") != before+1 {
		t.Fatal("event of the open conversation did not refetch")
	}
	works := f.count("work")
	deliver(m, event(localapi.EventChildChanged, localID, `{"child_id":"x","parent_id":"y","status":"completed"}`))
	if f.count("work") != works+1 {
		t.Fatal("child.changed did not refetch work")
	}
	all := f.count("info")
	deliver(m, event(localapi.EventResync, "", `{"reason":"slow_reader"}`))
	if f.count("info") != all+1 || f.count("submit") != 0 {
		t.Fatal("resync did not refetch everything, or resent input")
	}
}

func TestStepExpandAndSanitizedOutput(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "tab", "g", "j") // detail, first row, first step
	if rows := m.rows(); rows[m.row].Kind != localapi.RowStep {
		t.Fatalf("row %d is %s", m.row, rows[m.row].Kind)
	}
	if strings.Contains(screen(m), "value:") {
		t.Fatal("step expanded by default")
	}
	press(m, "enter")
	view := screen(m)
	if !strings.Contains(view, "value:") || !strings.Contains(view, "17") {
		t.Fatalf("expanded step lacks its value:\n%s", view)
	}
	press(m, "e")
	if !m.allExpanded() {
		t.Fatal("e did not expand all steps")
	}
	if !strings.Contains(screen(m), "truncated") {
		t.Fatalf("truncated output not marked:\n%s", screen(m))
	}
}

func TestOlderHistoryPrepends(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "tab", "g", "[")
	if len(f.befores) != 1 || f.befores[0] != 101 {
		t.Fatalf("history before = %v", f.befores)
	}
	rows := m.rows()
	if rows[0].ID != 90 || rows[m.row].ID != 101 {
		t.Fatalf("first=%d selected=%d", rows[0].ID, rows[m.row].ID)
	}
	// A refreshed snapshot keeps the loaded older rows.
	drive(m, m.fetch(keySnapshot))
	if m.rows()[0].ID != 90 {
		t.Fatal("snapshot refresh dropped loaded history")
	}
}

func TestWorkOpensChildTranscriptReadOnly(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "3")
	item, ok := m.selectedWork()
	if !ok || item.kind != workAgent || item.agent.Name != "researcher" {
		t.Fatalf("selected = %+v", item)
	}
	if !strings.Contains(screen(m), "read 3 of 5 sources") {
		t.Fatalf("agent detail missing:\n%s", screen(m))
	}
	press(m, "enter")
	if m.section != secConversations || m.open != item.agent.ID {
		t.Fatalf("section=%v open=%q", m.section, m.open)
	}
	if m.writable() || !strings.Contains(screen(m), labelChildReadOnly) {
		t.Fatalf("child transcript not read-only:\n%s", screen(m))
	}
}

func TestShellTailIsSanitized(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "3", "G")
	if _, ok := m.selectedShell(); !ok {
		t.Fatal("no shell selected")
	}
	view := m.View()
	if f.count("tail") == 0 || strings.Contains(view, "\x1b[31m") {
		t.Fatalf("tail calls=%d, raw escape present=%v", f.count("tail"), strings.Contains(view, "\x1b[31m"))
	}
	if !strings.Contains(screen(m), "error Command failed") {
		t.Fatalf("tail missing:\n%s", screen(m))
	}
}

func TestMemoryPinsRevisionAndOffersNewOne(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "4")
	rev := "3f9c2d7e8a1b4c5d6e7f8091a2b3c4d5e6f70812"
	if m.mem.revision != rev {
		t.Fatalf("revision = %q", m.mem.revision)
	}
	press(m, "enter") // people/
	if last := f.memArgs[len(f.memArgs)-1]; last != [2]string{rev, "people/"} {
		t.Fatalf("tree args = %v", last)
	}
	press(m, "j", "enter")
	if m.mem.file == nil || m.mem.file.Path != "people/sam.md" {
		t.Fatalf("file = %+v", m.mem.file)
	}
	deliver(m, event(localapi.EventMemoryCommitted, "", `{"revision":"4a0d3e8f9b2c5d6e7f8091a2b3c4d5e6f7081923"}`))
	if m.mem.revision != rev || !strings.Contains(screen(m), "New revision 4a0d3e8f") {
		t.Fatalf("revision changed or not offered:\n%s", screen(m))
	}
	press(m, "esc", "r")
	if last := f.memArgs[len(f.memArgs)-1]; last[0] != "" {
		t.Fatalf("r did not ask for the latest revision: %v", last)
	}
}

func TestHealthShowsTimingsAndFailedCall(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "5")
	if f.count("timings") == 0 || f.count("run_events") == 0 {
		t.Fatal("health did not load timings and run events")
	}
	view := screen(m)
	if !strings.Contains(view, "✗ ") || !strings.Contains(view, "Failed or interrupted calls: 1") {
		t.Fatalf("failed call not shown:\n%s", view)
	}
}

func TestCreateConversationOpensComposer(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "n")
	typeText(m, "Plans 🗒", false)
	press(m, "enter", "enter") // name, then no working directory
	if !strings.Contains(screen(m), "home default: codex/gpt-5.5 (high)") {
		t.Fatalf("model picker not shown:\n%s", screen(m))
	}
	press(m, "enter") // keep the home default model
	if len(f.creates) != 1 || !reflect.DeepEqual(f.creates[0], localapi.CreateConversationPayload{Name: "Plans 🗒"}) {
		t.Fatalf("creates = %+v", f.creates)
	}
	if m.open != "new00000000000000000000000000001" || m.focus != paneComposer {
		t.Fatalf("open=%q focus=%v", m.open, m.focus)
	}
}

// The new-conversation form sends the working directory and a catalog model
// with one of its thinking levels, and offers the directory again next time.
func TestCreateConversationWithWorkingDirectoryAndModel(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "n")
	typeText(m, "stead dev", false)
	press(m, "enter")
	typeText(m, "/home/owner/projects/stead", false)
	press(m, "enter")
	typeText(m, "sonnet", false)
	press(m, "enter")
	if m.prompt != promptThinking || !strings.Contains(screen(m), "Thinking level for claude-cli/sonnet") {
		t.Fatalf("thinking picker not shown:\n%s", screen(m))
	}
	press(m, "down", "down", "down", "down", "enter") // home default, low, medium, high, xhigh
	want := localapi.CreateConversationPayload{Name: "stead dev", CWD: "/home/owner/projects/stead", Provider: "claude-cli", Model: "sonnet", Thinking: "xhigh"}
	if len(f.creates) != 1 || !reflect.DeepEqual(f.creates[0], want) {
		t.Fatalf("creates = %+v", f.creates)
	}
	press(m, "esc", "n")
	typeText(m, "second", false)
	press(m, "enter")
	if m.prompt != promptCWD || m.input.Value() != want.CWD {
		t.Fatalf("prompt=%v cwd=%q, want the last working directory", m.prompt, m.input.Value())
	}
	press(m, "esc")
	if m.prompt != promptNone || m.form != nil || len(f.creates) != 1 {
		t.Fatalf("esc did not cancel: prompt=%v creates=%d", m.prompt, len(f.creates))
	}
}

// A model whose levels the daemon does not know takes typed thinking text.
func TestModelEditorPicksFromCatalog(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "tab", "m")
	if m.prompt != promptModel {
		t.Fatalf("prompt = %v, want the model picker", m.prompt)
	}
	if c := m.choices()[m.pickCursor]; c.model == nil || c.model.ID != "gpt-5.5" {
		t.Fatalf("cursor on %+v, want the current model", c)
	}
	press(m, "enter")
	if m.prompt != promptThinkingText {
		t.Fatalf("prompt = %v, want typed thinking", m.prompt)
	}
	typeText(m, "medium", false)
	press(m, "enter")
	press(m, "m", "down", "enter", "enter") // claude-cli/opus, thinking unchanged
	want := []localapi.ModelSelection{{Provider: "codex", Model: "gpt-5.5", Thinking: "medium"}, {Provider: "claude-cli", Model: "opus"}}
	if !reflect.DeepEqual(f.models, want) {
		t.Fatalf("model.set calls = %+v", f.models)
	}
	if !strings.Contains(m.status, "applies from the next run") {
		t.Fatalf("status = %q", m.status)
	}
}

func TestModelEditorRefusedOnChild(t *testing.T) {
	m, f := newTestModel(t)
	press(m, "3", "enter", "m")
	if m.prompt != promptNone || !strings.Contains(m.status, "read-only") || f.count("models") != 0 {
		t.Fatalf("prompt=%v status=%q", m.prompt, m.status)
	}
}

func TestSearchFiltersConversations(t *testing.T) {
	m, _ := newTestModel(t)
	press(m, "/")
	typeText(m, "mail", false)
	if items := m.convItems(); len(items) != 1 || items[0].ID != slackID {
		t.Fatalf("items = %+v", items)
	}
	press(m, "esc")
	if len(m.convItems()) != 3 {
		t.Fatal("esc did not clear the filter")
	}
}

func TestKeyAliasesFromConfig(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"tui":{"keyAliases":{"ς":"q"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	m := New(context.Background(), newFake(t), home)
	_, cmd := m.Update(keyMsg("ς"))
	if cmd == nil {
		t.Fatal("aliased key: no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("aliased key did not quit")
	}
}

func TestQuitKeys(t *testing.T) {
	for _, k := range []string{"q", "ctrl+c"} {
		m, _ := newTestModel(t)
		_, cmd := m.Update(keyMsg(k))
		if cmd == nil {
			t.Fatalf("%s: no command", k)
		}
		if _, ok := cmd().(tea.QuitMsg); !ok {
			t.Fatalf("%s did not quit", k)
		}
	}
}

func TestCleanRemovesTerminalControl(t *testing.T) {
	got := clean("a\x1b[2J\x1b]0;title\x07b\x07c\td\re")
	if got != "ab\uFFFDc    de" {
		t.Fatalf("clean = %q", got)
	}
}

func TestGoldenScreens(t *testing.T) {
	cases := []struct {
		name string
		keys []string
	}{
		{"home", []string{"1"}},
		{"conversation", []string{"tab", "g", "j", "enter"}},
		{"slack", []string{"G"}},
		{"work", []string{"3"}},
		{"memory", []string{"4", "j"}},
		{"health", []string{"5"}},
		{"help", []string{"?"}},
		{"model", []string{"tab", "m"}},
		{"thinking", []string{"n", "stead", "enter", "enter", "opus", "enter"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, _ := newTestModel(t)
			m.recent = nil
			press(m, c.keys...)
			got := screen(m)
			path := filepath.Join("testdata", c.name+".golden")
			if *update {
				if err := os.MkdirAll("testdata", 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if got != string(want) {
				t.Fatalf("%s differs (go test -update to accept):\n%s", c.name, got)
			}
			for i, l := range strings.Split(got, "\n") {
				if w := ansi.StringWidth(l); w != m.width {
					t.Fatalf("line %d width %d, want %d: %q", i, w, m.width, l)
				}
			}
		})
	}
}

type panicModel struct{}

func (panicModel) Init() tea.Cmd { return func() tea.Msg { panic("client bug") } }

func (panicModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) { return panicModel{}, nil }

func (panicModel) View() string { return "x" }

// A panic in a command (where all client I/O runs) ends the program with an
// error and restores the terminal: alternate screen left, cursor shown.
func TestPanicInCommandRestoresTerminal(t *testing.T) {
	var out strings.Builder
	// No input reader: Bubble Tea's cancelreader races with its own shutdown
	// under -race (upstream); the restore sequences come from the renderer.
	_, err := tea.NewProgram(panicModel{}, tea.WithAltScreen(), tea.WithInput(nil), tea.WithOutput(&out)).Run()
	if err == nil {
		t.Fatal("panic did not end the program with an error")
	}
	if s := out.String(); !strings.Contains(s, "\x1b[?1049l") || !strings.Contains(s, "\x1b[?25h") {
		t.Fatalf("terminal not restored: %q", s)
	}
}

func TestHomeNowListsUnsettledSubagents(t *testing.T) {
	m, _ := newTestModel(t)
	m.work = []localapi.WorkTree{{RootID: localID, Agents: []localapi.WorkAgent{
		{Name: "queued", Status: "pending", Progress: "not started"},
		{Name: "blocked", Status: "waiting", Progress: "needs input"},
		{Name: "busy", Status: "running", ElapsedSeconds: 90, Progress: "reading"},
		{Name: "done", Status: "completed"},
	}}}
	home := strings.Join(m.homeLines(), "\n")
	for _, want := range []string{"○ subagent queued · pending · not started", "○ subagent blocked · waiting · needs input", "● subagent busy · 1m 30s · reading"} {
		if !strings.Contains(home, want) {
			t.Errorf("home lacks %q:\n%s", want, home)
		}
	}
	if strings.Contains(home, "subagent done") {
		t.Errorf("home lists a completed subagent:\n%s", home)
	}
}

// "/goal" acts through the API and is never sent as a message.
func TestGoalCommand(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	say := func(text string) {
		t.Helper()
		m.composer.SetValue(text)
		press(m, "enter")
	}
	say("/goal ship it")
	if len(f.goals)+len(f.submits) != 0 || !strings.Contains(m.status, "cannot set goals") || m.composer.Value() == "" {
		t.Fatalf("goals %v submits %v status %q", f.goals, f.submits, m.status)
	}
	m.info.Capabilities = append(m.info.Capabilities, "goal")
	say("/goal")
	if !strings.Contains(m.status, "No goal here") {
		t.Fatal(m.status)
	}
	say("/goal pause")
	if !strings.Contains(m.status, "no goal to pause") {
		t.Fatal(m.status)
	}
	say("/goal ship it\nuntil all tests pass")
	if !slices.Equal(f.goals, []string{"set ship it\nuntil all tests pass"}) || !strings.Contains(m.status, "Goal sent") {
		t.Fatal(f.goals, m.status)
	}
	set := func(s localapi.Snapshot) {
		f.snapshots[localID] = s
		for i := range f.roots {
			if f.roots[i].ID == localID {
				f.roots[i].Goal = s.Conversation.Goal
			}
		}
	}
	s := f.snapshots[localID]
	s.Conversation.Goal = &localapi.Goal{ID: "goal-1", Text: "ship it", State: localapi.GoalActive}
	set(s)
	drive(m, m.fetch(keySnapshot))
	say("/goal another")
	if len(f.goals) != 1 || !strings.Contains(m.status, "/goal clear first") || m.composer.Value() != "/goal another" {
		t.Fatal(f.goals, m.status)
	}
	say("/goal")
	if !strings.Contains(m.status, "working on it") {
		t.Fatal(m.status)
	}
	for _, word := range []string{"pause", "resume", "clear"} {
		say("/goal " + word)
	}
	if !slices.Equal(f.goals[1:], []string{"goal.pause goal-1", "goal.resume goal-1", "goal.clear goal-1"}) || m.status != "Goal cleared." || len(m.pending) != 1 {
		t.Fatal(f.goals, m.status, len(m.pending))
	}
	f.commandErr = &localclient.Error{Status: 409, Code: localapi.CodeConflict, Message: "another goal is already waiting to start here"}
	s.Conversation.Goal = nil
	set(s)
	drive(m, m.fetch(keySnapshot))
	say("/goal later")
	if m.composer.Value() != "/goal later" {
		t.Fatalf("a refused goal comes back as it was typed: %q", m.composer.Value())
	}
}

// A goal that the daemon cannot read is unknown: nothing says that there is
// none, no new one is sent, and one that was read before can still be cleared.
func TestUnavailableGoal(t *testing.T) {
	m, f := newTestModel(t)
	openLocalComposer(t, m)
	m.info.Capabilities = append(m.info.Capabilities, "goal")
	say := func(text string) {
		t.Helper()
		m.composer.SetValue(text)
		press(m, "enter")
	}
	list := func(unavailable bool) {
		t.Helper()
		for i := range f.roots {
			if f.roots[i].ID == localID {
				f.roots[i].GoalUnavailable = unavailable
			}
		}
		drive(m, m.fetch(keyConvs))
	}
	snapshot := f.snapshots[localID]
	delete(f.snapshots, localID) // the daemon refuses it while the goal is unreadable
	list(true)
	for _, text := range []string{"/goal", "/goal pause", "/goal ship it"} {
		say(text)
		if len(f.goals) != 0 || !strings.Contains(m.status, "cannot be read now") || m.composer.Value() != text {
			t.Fatalf("%s: goals %v status %q draft %q", text, f.goals, m.status, m.composer.Value())
		}
	}
	// Shown before: the snapshot now fails, and the list loses the row.
	f.roots = slices.Clone(f.roots)
	at := slices.IndexFunc(f.roots, func(c localapi.Conversation) bool { return c.ID == localID })
	f.roots[at].Goal = &localapi.Goal{ID: "goal-1", Text: "ship it", State: localapi.GoalActive}
	list(false)
	f.roots[at].Goal = nil
	list(true)
	f.roots = slices.Delete(f.roots, at, at+1)
	drive(m, m.fetch(keyConvs))
	say("/goal")
	if !strings.Contains(m.status, "as last read: Goal (working on it") {
		t.Fatal(m.status)
	}
	say("/goal clear")
	if !slices.Equal(f.goals, []string{"goal.clear goal-1"}) {
		t.Fatal(f.goals, m.status)
	}
	f.snapshots[localID] = snapshot
	drive(m, m.fetch(keySnapshot))
	say("/goal")
	if !strings.Contains(m.status, "No goal here") {
		t.Fatal(m.status)
	}
}

// Refused text is never joined with another draft when one of them is a goal.
func TestRefusedGoalIsKeptApart(t *testing.T) {
	m, _ := newTestModel(t)
	openLocalComposer(t, m)
	for _, c := range []struct {
		refused pending
		draft   string
		back    string
	}{
		{pending{text: "ship it", goal: true}, "an ordinary draft", "/goal ship it"},
		{pending{text: "an ordinary message"}, "/goal ship it", "an ordinary message"},
	} {
		p := c.refused
		p.requestID, p.kind, p.conversation = "r", localapi.CommandInputSubmit, localID
		m.composer.SetValue(c.draft)
		m.reject(&p, "Not accepted.")
		if m.composer.Value() != c.draft {
			t.Fatalf("mixed: %q", m.composer.Value())
		}
		m.composer.SetValue("x")
		press(m, "backspace")
		if m.composer.Value() != c.back || len(m.held) != 0 {
			t.Fatalf("composer %q held %v", m.composer.Value(), m.held)
		}
	}
	m.composer.Reset()
	m.reject(&pending{requestID: "r", kind: localapi.CommandInputSubmit, conversation: slackID, text: "ship it", goal: true}, "Not accepted.")
	if m.composer.Value() != "" || len(m.held) != 1 {
		t.Fatalf("a goal came back in another conversation: %q", m.composer.Value())
	}
}
