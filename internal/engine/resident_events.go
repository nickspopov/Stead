package engine

import (
	"context"

	"github.com/nickspopov/stead/internal/store"
)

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

const (
	EventResidentReply   = "resident.reply"
	EventResidentChanged = "resident.changed"
)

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
