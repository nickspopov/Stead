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

func (e *Engine) respondAdmitted(ctx context.Context, id, text string, images, files json.RawMessage, inputKey string, next func(context.Context, string, bool) (bool, error), try bool) (answer string, started bool, err error) {
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return "", false, errors.New("engine is closed")
	}
	s := e.get(id)
	if try {
		e.preemptPreparation(s)
		select {
		case s.gate <- struct{}{}:
			started = true
		default:
			return "", false, nil
		}
	} else {
		if err := e.awaitGate(ctx, s); err != nil {
			return "", false, err
		}
		started = true
	}
	// prepare starts background preparation that took over the gate.
	var prepare func()
	defer func() {
		e.TouchKernel(id)
		if prepare == nil {
			<-s.gate
		} else {
			prepare()
		}
	}()
	t := &turn{e: e, ctx: ctx, id: id, s: s, inputKey: inputKey, next: next}
	e.mu.Lock()
	startConvGen, startDefGen := s.selectionGen, e.defaultSelectionGen
	e.mu.Unlock()
	ctx = e.pinDefault(ctx, id)
	config, inherited, err := e.modelConfigWithSource(ctx, id)
	if err != nil {
		return "", started, err
	}
	ctx = context.WithValue(ctx, runConfigKey{}, runConfig{id, config})
	ctx = context.WithValue(ctx, memoryConversationKey{}, id)
	ctx = pinProjectInstructions(ctx, config.WorkingDirectory)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t.ctx, t.config = ctx, config
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return "", started, errors.New("engine is closed")
	}
	if e.stopping[id] > 0 {
		e.mu.Unlock()
		if try {
			return "", false, nil
		}
		return "", started, ErrStopping
	}
	e.dropWarmLocked(id)
	s.cancel = cancel
	e.mu.Unlock()
	// The run's cancellation stays registered until the hand-off decision,
	// so a Stop is never missed.
	defer func() {
		e.mu.Lock()
		s.cancel = nil
		if t.resident != nil {
			prepare = t.resident.handOffLocked(t, startConvGen, startDefGen, inherited)
		}
		e.mu.Unlock()
	}()
	var message store.Message
	var incomingEpoch int64
	if message, incomingEpoch, err = t.admit(text, images, files); err != nil {
		return "", started, err
	}
	var out phaseOutcome
	if out, err = t.start(message, incomingEpoch); err != nil {
		return "", started, err
	}
	if out == phaseDone {
		return "", started, nil
	}
	defer func() {
		if !t.finished {
			err = t.failRun(err)
		}
	}()
	t.steps = config.MaxSteps
	if t.steps == 0 {
		t.steps = 200
	}
	defer func() {
		if !t.toolStarted.IsZero() {
			e.recordRunEvent(t.ctx, t.run, id, "tool", t.toolDetail, t.toolStarted, runEventStatus(err))
		}
	}()
	// The base prompt and owner instructions are pinned for the run so its
	// requests and in-run context.inspect share one cacheable prefix.
	ownerSection, _, err := e.ownerInstructionsSection(t.ctx)
	if err != nil {
		return "", started, err
	}
	if ownerSection != "" && t.resident == nil {
		_, reflector, reflErr := e.reflectorRun(t.ctx, id)
		if reflErr != nil {
			return "", started, reflErr
		}
		if reflector {
			ownerSection = ""
		}
	}
	t.ctx = withPinnedOwnerInstructions(t.ctx, ownerSection)
	if t.resident != nil {
		t.runSystem, err = t.resident.prompt(t)
	} else {
		t.runSystem, err = e.basePrompt(t.ctx, id, config)
	}
	if err != nil {
		return "", started, err
	}
	t.notes = stepNotes{goal: map[int64]string{}, context: map[int64]string{}}
	for step := 0; step < t.steps; step++ {
		if err = t.beforeStep(); err != nil {
			return "", started, err
		}
		st := stepState{step: step}
		if err = t.build(&st); err != nil {
			return "", started, err
		}
		if out, err = t.ask(&st); err != nil {
			return "", started, err
		}
		switch out {
		case phaseNext:
			continue
		case phaseRetry:
			step--
			continue
		}
		if out, err = t.settle(&st); err != nil {
			return "", started, err
		}
		if out == phaseNext {
			continue
		}
		if st.answered {
			if answer, out, err = t.answer(&st); err != nil {
				return "", started, err
			}
			if out == phaseDone {
				return answer, started, nil
			}
			continue
		}
		if err = t.runTools(&st); err != nil {
			return "", started, err
		}
	}
	if answer, err = t.limit(); err != nil {
		return "", started, err
	}
	return answer, started, nil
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

func (t *turn) failRun(err error) error {
	if settleErr := t.e.settleGoalUsage(context.WithoutCancel(t.ctx), t.id); settleErr != nil {
		err = errors.Join(err, settleErr)
	}
	status := "failed"
	if errors.Is(err, context.Canceled) || errors.Is(t.ctx.Err(), context.Canceled) || errors.Is(err, ErrResidentOff) {
		status = "cancelled"
	}
	var finishErr error
	if status == "failed" {
		f := newRunFailure(t.ctx, t.failure, err)
		err = f
		finishErr = t.e.Store.FailRun(context.WithoutCancel(t.ctx), t.run, f.label)
	} else {
		finishErr = t.e.Store.FinishRun(context.WithoutCancel(t.ctx), t.run, status, nil)
	}
	if finishErr != nil {
		err = errors.Join(err, finishErr)
	} else {
		notice := ""
		if status == "failed" && !t.facts.child && t.e.Observer != nil {
			notice = t.e.failureNotice(context.WithoutCancel(t.ctx), t.run)
		}
		t.e.observeRun(t.ctx, EventRunFinished, t.id, t.run, status, notice)
	}
	return err
}

func (t *turn) limit() (string, error) {
	if err := t.ctx.Err(); err != nil {
		return "", err
	}
	note := t.e.suspendGoalAtStepLimit(context.WithoutCancel(t.ctx), t.id, t.steps)
	if err := t.e.recordHostStop(t.ctx, t.run, t.id, note); err != nil {
		return "", err
	}
	final := store.Message{Role: "assistant", Text: withHostNote(t.lastText, note), Source: assistantSource}
	runNotice := replyNotice(t.route, final.Text)
	var err error
	if final.ID, err = t.e.Store.CompleteRun(t.ctx, t.run, final, runNotice == NoticeReply, nil); err != nil {
		return "", err
	}
	t.finished = true
	t.e.observeMessages(t.id, t.run, []store.Message{final})
	t.e.observeRun(t.ctx, EventRunFinished, t.id, t.run, "completed", runNotice)
	if t.resident != nil {
		t.resident.completedAtLimit()
	}
	t.e.maybeReflect(context.WithoutCancel(t.ctx), t.id)
	return final.Text, nil
}
