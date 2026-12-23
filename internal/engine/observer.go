package engine

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

// Event is an in-process, post-commit change notification. It tells clients
// which committed rows to refetch; it is not durable execution truth and is
// lost on restart. Seq is assigned by Hub and is only a per-instance ordering hint.
type Event struct {
	Seq            uint64
	Kind           string
	ConversationID string
	RunID          string
	// ChildID is set on child.changed, which is delivered to the parent conversation.
	ChildID    string
	ShellID    string
	Role       string
	ToolCallID string
	// MessageID is the committed row on message.appended.
	MessageID int64
	ToolName  string
	Status    string
	// Notice is set on run.finished when the run concerns the owner in the
	// local chat: NoticeReply or NoticeFailed.
	Notice string
	// Failure and FailedModel are store.RunSummary Failure and Model, on
	// run.finished of a failed run.
	Failure, FailedModel string
	// Background is true when the conversation is opted into Background.
	Background bool
	// Sections names the client views to refetch for snapshot.invalidate.
	Sections []string
	// DurationNS is set on tool.finished for an executed cell; zero is unknown.
	DurationNS int64
	At         time.Time

	// JobID and OccurrenceID are set on job.occurred.
	JobID, OccurrenceID string

	// ReminderID is set on reminder.due.
	ReminderID string

	// Reply is set on resident.reply.
	Reply *ResidentReply

	// Lifecycle is set on resident.changed.
	Lifecycle *ResidentLifecycle
}

// ResidentLifecycle is the Resident's committed mode and epoch read when
// resident.changed was published.
type ResidentLifecycle struct {
	Mode  string
	Epoch int64
}

// ResidentReply is a committed Resident reply decision: a final selected for
// input TargetMessageID (Kind final, MessageID the final row) or an explicit
// action (Kind message or reaction, ActionSeq and ActionID).
type ResidentReply struct {
	Kind, Audience  string
	MessageID       int64
	ActionSeq       int64
	ActionID        string
	TargetMessageID int64
}

// ModelDelayed is transient: reconnecting clients can recover the warning
// from the active run, but it never becomes a property of a past run.
func (e *Engine) ModelDelayed(run string) bool {
	_, ok := e.modelWaits.Load(run)
	return ok
}

// Event kinds emitted by Engine.
const (
	EventSnapshotInvalidate = "snapshot.invalidate"
	EventRunStarted         = "run.started"
	EventRunFinished        = "run.finished"
	EventMessageAppended    = "message.appended"
	EventToolStarted        = "tool.started"
	EventToolFinished       = "tool.finished"
	EventChildChanged       = "child.changed"
	EventShellChanged       = "shell.changed"
	// EventMemoryCommitted covers agent memory changes (memoryMutations) only, not
	// compaction commits.
	EventMemoryCommitted = "memory.committed"
	EventResidentReply   = "resident.reply"
	EventResidentChanged = "resident.changed"
)

// Observer (Engine.Observer, optional) receives events after the corresponding store commit. Implementations
// must return promptly and never block runtime work.
type Observer interface{ Observe(Event) }

func (e *Engine) observe(event Event) {
	if e.Observer == nil {
		return
	}
	event.At = time.Now().UTC()
	e.Observer.Observe(event)
}

// Run notices on run.finished.
const (
	// NoticeReply: a completed ordinary run whose nonempty final answers in
	// the local chat. Resident replies are reported by resident.reply.
	NoticeReply = "reply"
	// NoticeFailed: a failed local or Resident run with direct local owner input.
	NoticeFailed = "failed"
)

// replyNotice follows the run's reply route: child, Slack and Resident routes
// do not answer in the local chat, and an empty final is silence.
func replyNotice(route, final string) string {
	if (route == routeLocalOwner || route == routeLocal) && strings.TrimSpace(final) != "" {
		return NoticeReply
	}
	return ""
}

// failureNotice excludes failures of purely background work. Unlike the
// Slack failure notice it does not follow the Resident's reply mode: the
// local owner learns that a run with their input failed.
func (e *Engine) failureNotice(ctx context.Context, run string) string {
	if local, err := e.Store.RunLocalInput(ctx, run); err != nil || !local {
		return ""
	}
	return NoticeFailed
}

func (e *Engine) conversationBackground(ctx context.Context, id string) (bg bool, known bool) {
	if e.Store == nil || id == "" {
		return false, true
	}
	b, err := e.Store.ConversationBackground(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, true
		}
		return false, false
	}
	return b, true
}

// observeRun also notifies a parent conversation that its child changed state.
func (e *Engine) observeRun(ctx context.Context, kind, id, run, status, notice string) {
	if e.Observer == nil {
		return
	}
	bg, known := e.conversationBackground(context.WithoutCancel(ctx), id)
	if bg || !known {
		notice = ""
	}
	event := Event{Kind: kind, ConversationID: id, RunID: run, Status: status, Notice: notice, Background: bg || !known}
	if status == "failed" {
		// Best effort: a transcript page names the same failure.
		if runs, err := e.Store.RunSummaries(context.WithoutCancel(ctx), id, []string{run}); err == nil && len(runs) == 1 {
			event.Failure, event.FailedModel = runs[0].Failure, runs[0].Model
		}
	}
	e.observe(event)
	if kind == EventRunFinished && status == "completed" {
		e.observeResidentFinal(context.WithoutCancel(ctx), id, run)
	}
	if e.Tasks == nil {
		return
	}
	if parent, isChild, err := e.Tasks.Parent(context.WithoutCancel(ctx), id); err == nil && isChild {
		e.observe(Event{Kind: EventChildChanged, ConversationID: parent, ChildID: id, RunID: run, Status: status})
	}
}

// observeResidentFinal reports a final the finished run selected for one of
// its inputs; ordinary runs and runs without a selected final report nothing.
func (e *Engine) observeResidentFinal(ctx context.Context, id, run string) {
	view, err := e.Store.ResidentRun(ctx, run)
	if err != nil || view.FinalTargetID == 0 {
		return
	}
	for _, in := range view.Inputs {
		if in.MessageID == view.FinalTargetID {
			e.observe(Event{Kind: EventResidentReply, ConversationID: id, RunID: run,
				Reply: &ResidentReply{Kind: "final", Audience: in.Audience, MessageID: view.FinalMessageID, TargetMessageID: in.MessageID}})
		}
	}
}

// observeResidentAction reports a newly recorded explicit Resident action.
func (e *Engine) observeResidentAction(a store.ResidentAction) {
	if e.Observer == nil {
		return
	}
	e.observe(Event{Kind: EventResidentReply, ConversationID: a.ConversationID, RunID: a.RunID,
		Reply: &ResidentReply{Kind: a.Kind, Audience: a.Audience, ActionSeq: a.Seq, ActionID: a.ID, TargetMessageID: a.TargetMessageID}})
}

// ObserveResidentChanged publishes resident.changed with the current state of
// Resident id. Call it after a committed creation, mode transition, drain end
// or settings write. It wakes nothing.
func (e *Engine) ObserveResidentChanged(ctx context.Context, id string) {
	e.dropWarm(id)
	if e.Observer == nil {
		return
	}
	e.residentChangedMu.Lock()
	defer e.residentChangedMu.Unlock()
	state, err := e.Store.Resident(context.WithoutCancel(ctx), id)
	if err != nil {
		return
	}
	e.observe(Event{Kind: EventResidentChanged, ConversationID: id, Lifecycle: &ResidentLifecycle{Mode: state.Mode, Epoch: state.Epoch}})
}

// observeMessages reports committed history rows; each message carries its row ID.
func (e *Engine) observeMessages(id, run string, messages []store.Message) {
	if e.Observer == nil {
		return
	}
	for _, m := range messages {
		e.observe(Event{Kind: EventMessageAppended, ConversationID: id, RunID: run, MessageID: m.ID, Role: m.Role, ToolCallID: m.ToolCallID, ToolName: m.ToolName})
	}
}

// withIDs sets the committed row IDs returned by Store.AppendBatch.
func withIDs(messages []store.Message, ids []int64) []store.Message {
	for i := range messages {
		messages[i].ID = ids[i]
	}
	return messages
}

// observeToolResult reports a committed tool result row and finishes its call.
// Status is ok, error, or interrupted for a host repair row.
func (e *Engine) observeToolResult(id, run string, message int64, call, name, status string, started time.Time) {
	if e.Observer == nil {
		return
	}
	e.observeMessages(id, run, []store.Message{{ID: message, Role: "tool", ToolCallID: call, ToolName: name}})
	event := Event{Kind: EventToolFinished, ConversationID: id, RunID: run, ToolCallID: call, ToolName: name, Status: status}
	if !started.IsZero() {
		event.DurationNS = int64(time.Since(started))
	}
	e.observe(event)
}

// Hub fans events out to bounded subscribers and keeps a short replay window so
// a client can subscribe after reading a snapshot without missing a change.
// A subscriber that falls behind is closed with Overflowed set; it must resync.
type Hub struct {
	mu     sync.Mutex
	seq    uint64
	recent []Event
	subs   map[*Subscription]struct{}
}

const (
	hubReplayEvents      = 512
	DefaultSubscriberCap = 256
)

func NewHub() *Hub { return &Hub{subs: map[*Subscription]struct{}{}} }

type Subscription struct {
	hub        *Hub
	events     chan Event
	overflowed bool
	closed     bool
}

// Events closes when the subscription is closed or overflowed.
func (s *Subscription) Events() <-chan Event { return s.events }

// Overflowed reports whether the hub dropped this subscriber for being slow.
func (s *Subscription) Overflowed() bool {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	return s.overflowed
}

func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.drop(s)
}

// Seq returns the sequence number of the latest published event.
func (h *Hub) Seq() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.seq
}

// Subscribe registers a subscriber with capacity events of buffering. When
// after is nonzero, retained events with Seq > after are queued first; ok is
// false when the window no longer covers after (or after is in the future), and
// the caller must resync from a fresh snapshot instead.
func (h *Hub) Subscribe(after uint64, capacity int) (sub *Subscription, ok bool) {
	if capacity < 1 {
		capacity = DefaultSubscriberCap
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var replay []Event
	ok = true
	if after > 0 {
		switch {
		case after > h.seq:
			ok = false
		case after < h.seq:
			if len(h.recent) == 0 || h.recent[0].Seq > after+1 {
				ok = false
			} else {
				for _, event := range h.recent {
					if event.Seq > after {
						replay = append(replay, event)
					}
				}
			}
		}
	}
	if !ok {
		return nil, false
	}
	if len(replay) > capacity {
		capacity = len(replay) + capacity
	}
	sub = &Subscription{hub: h, events: make(chan Event, capacity)}
	for _, event := range replay {
		sub.events <- event
	}
	h.subs[sub] = struct{}{}
	return sub, true
}

// Observe never blocks: a full subscriber is dropped and must resync.
func (h *Hub) Observe(event Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.seq++
	event.Seq = h.seq
	if len(h.recent) == hubReplayEvents {
		copy(h.recent, h.recent[1:])
		h.recent = h.recent[:hubReplayEvents-1]
	}
	h.recent = append(h.recent, event)
	for sub := range h.subs {
		select {
		case sub.events <- event:
		default:
			sub.overflowed = true
			h.drop(sub)
		}
	}
}

func (h *Hub) drop(sub *Subscription) {
	if sub.closed {
		return
	}
	sub.closed = true
	delete(h.subs, sub)
	close(sub.events)
}
