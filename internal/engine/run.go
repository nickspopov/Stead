package engine

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

type phaseOutcome int

const (
	phaseContinue phaseOutcome = iota
	phaseNext
	phaseRetry
	phaseDone
)

type turn struct {
	e                 *Engine
	ctx               context.Context
	id                string
	s                 *session
	inputKey          string
	next              func(context.Context, string, bool) (bool, error)
	config            Config
	resident          *residentTurn
	facts             routeFacts
	route             string
	run               string
	finished          bool
	steps             int
	textContinuations int
	countedGoal       string // the goal this run is counted as a turn of
	lastText          string
	runSystem         string
	notes             stepNotes
	// A provider context overflow is retried once per run after compaction;
	// overflowErr keeps it until a step built after it commits, so a Resident
	// steered off the retry's answer folds again and a failure reports it.
	overflowErr     error
	overflowRetried bool
	nativeRequested bool // the last response has native calls to allow
	failure         string
	toolStarted     time.Time
	toolDetail      string
}

type stepState struct {
	step          int
	history       []store.Message
	skillSnapshot skills.Catalog
	system        string
	baseSystem    string
	routingAccept map[string]json.RawMessage
	notice        contextmanager.Assembly
	pin           *memoryPin
	messages      []provider.Message
	seenGoal      *goalSeen
	goalID        string
	modelStarted  time.Time
	req           provider.Request
	result        provider.Result
	answered      bool
	continueGoal  bool
	finalNote     string
	stepLimit     bool
	assistant     store.Message
}

func (t *turn) admit(text string, images, files json.RawMessage) (store.Message, int64, error) {
	incomingEpoch := input.ResidentEpoch(t.ctx)
	if admissionErr := t.e.RequireSessionAdmission(t.ctx, t.id); admissionErr != nil {
		if incomingEpoch != 0 && errors.Is(admissionErr, ErrResidentOff) {
			return store.Message{}, 0, input.ErrResidentFenced
		}
		return store.Message{}, 0, admissionErr
	}
	var err error
	if t.resident, err = admitResident(t, incomingEpoch); err != nil {
		return store.Message{}, 0, err
	}
	if err = t.e.reconcileTools(t.ctx, t.id); err != nil {
		return store.Message{}, 0, err
	}
	source, err := t.e.inputSource(t.ctx, t.inputKey)
	if err != nil {
		return store.Message{}, 0, err
	}
	hostAt, _ := t.ctx.Value(hostTextKey{}).(int)
	if images == nil && files == nil {
		var appended int
		if text, images, files, appended, err = t.e.inputAttachments(t.ctx, t.id, t.inputKey, input.Neutralize(text)); err != nil {
			return store.Message{}, 0, err
		}
		hostAt = max(hostAt, appended)
	}
	if source.Kind == "owner" {
		// Owner text is stored unchanged below, so the offset holds.
		source.HostTextAt = hostAt
	}
	if t.facts, err = t.e.routeFacts(t.ctx, t.id); err != nil {
		return store.Message{}, 0, err
	}
	t.facts.resident = t.resident != nil
	if t.route, err = t.e.runRoute(t.ctx, t.id, t.inputKey, t.facts); err != nil {
		return store.Message{}, 0, err
	}
	if text, err = t.e.withEventNote(t.ctx, text, t.route, source); err != nil {
		return store.Message{}, 0, err
	}
	if t.resident != nil {
		t.resident.reconcileIdle(t)
	}
	return store.Message{Role: "user", Text: text, Images: images, Files: files, Source: source}, incomingEpoch, nil
}

func (t *turn) start(message store.Message, incomingEpoch int64) (phaseOutcome, error) {
	var run string
	var inputID int64
	err := t.e.storeInput(t.ctx, t.id, t.inputKey, message, func(m store.Message) (err error) {
		if t.resident != nil {
			run, inputID, err = t.resident.startRun(t, m)
		} else {
			run, inputID, err = t.e.Store.StartRunMessage(t.ctx, t.id, m, t.inputKey)
		}
		return err
	})
	if errors.Is(err, errResumeObsolete) {
		return phaseDone, nil // nothing to answer: no run, no row
	}
	if t.resident != nil {
		err = t.resident.startError(err, incomingEpoch)
	}
	if err != nil {
		return phaseContinue, err
	}
	t.run = run
	t.e.observeMessages(t.id, t.run, []store.Message{{ID: inputID, Role: "user"}})
	t.e.observeRun(t.ctx, EventRunStarted, t.id, t.run, "running", "")
	e, id := t.e, t.id
	onWait := func(delayed bool) {
		if delayed {
			e.modelWaits.Store(run, true)
		} else {
			e.modelWaits.Delete(run)
		}
		e.observe(Event{Kind: EventSnapshotInvalidate, ConversationID: id, Sections: []string{"conversations"}})
	}
	t.ctx = provider.WithModelWait(t.ctx, onWait)
	return phaseContinue, nil
}
