package engine

import (
	"context"
	"errors"
	"fmt"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func (t *turn) beforeStep() error {
	if err := t.ctx.Err(); err != nil {
		return err
	}
	if t.resident != nil {
		if err := t.resident.requireEpoch(t); err != nil {
			return err
		}
	}
	if _, err := t.e.taskSteering(t.ctx, t.id, t.run, t.inputKey, t.facts, &t.route); err != nil {
		return err
	}
	if t.next != nil {
		if _, err := t.next(t.ctx, t.run, false); err != nil {
			return err
		}
	}
	if t.resident != nil {
		if err := t.resident.reconcileMemory(t); err != nil {
			return err
		}
	}
	return nil
}

func (t *turn) build(st *stepState) error {
	hostStarted := time.Now()
	if t.e.Context == nil {
		var readErr error
		if st.history, readErr = t.e.Store.Messages(t.ctx, t.id); readErr != nil {
			return readErr
		}
	}
	if t.e.Skills != nil {
		var skillErr error
		st.skillSnapshot, skillErr = t.e.projectSkills(t.config).Discover()
		if skillErr != nil {
			return skillErr
		}
	}
	st.system = t.runSystem
	stepSuffix := ""
	if t.resident != nil {
		var note string
		var err error
		note, st.routingAccept, err = t.resident.routingNote(t)
		if err != nil {
			return err
		}
		if note != "" {
			stepSuffix = "\n\n# Slack routing backup\n" + note
			st.system += stepSuffix
		}
	}
	t.e.recordRunEvent(t.ctx, t.run, t.id, "host", "prompt", hostStarted, "ok")
	if t.resident == nil {
		compactStarted := time.Now()
		compactNotice, compactErr := t.e.applyPendingCompaction(t.ctx, t.id, st.system)
		if compactErr != nil {
			t.failure = contextFailure(compactErr, store.FailureContextCompaction)
			return compactErr
		}
		t.e.recordRunEvent(t.ctx, t.run, t.id, "host", "compaction-check", compactStarted, "ok")
		st.system += compactNotice
	}
	memoryRevision := ""
	st.baseSystem = st.system
	if t.e.Context != nil {
		var assembly contextmanager.Assembly
		var buildErr error
		if t.resident != nil {
			assembly, buildErr = t.resident.buildContext(t, st.baseSystem, stepSuffix)
		} else {
			buildStarted := time.Now()
			assembly, buildErr = t.e.Context.Build(t.ctx, t.id, st.baseSystem)
			t.e.recordRunEvent(t.ctx, t.run, t.id, "host", "context-build", buildStarted, runEventStatus(buildErr))
		}
		if buildErr != nil {
			t.failure = contextFailure(buildErr, store.FailureHostInternal)
			return errors.Join(t.overflowErr, buildErr)
		}
		st.history = assembly.History
		st.system = assembly.System
		memoryRevision = assembly.Manifest.MemorySHA
		st.notice = assembly
		for k, v := range st.routingAccept {
			st.notice.Accept[k] = v
		}
	} else if t.e.Memory != nil {
		snapshot, snapshotErr := (memorySource{t.e}).Snapshot(t.ctx)
		if snapshotErr != nil {
			return snapshotErr
		}
		memoryRevision = snapshot.Revision
		st.system += "\n\n" + snapshot.Text
	}
	st.pin = &memoryPin{view: memory.Pinned(memoryRevision)}
	var err error
	if st.messages, err = t.projectHistory(st.history); err != nil {
		return err
	}
	goal, promptGoal, goalErr := t.e.goalPrompt(t.ctx, t.id)
	st.seenGoal = &goalSeen{promptGoal}
	if goalErr != nil {
		return goalErr
	}
	var budget *contextmanager.Budget
	if t.e.Context != nil && !st.notice.Manifest.Budget.Unbounded {
		b := st.notice.Manifest.Budget
		if t.resident != nil {
			b.EstimatedInputTokens = b.Level()
		}
		budget = &b
	}
	noticeSent, notesErr := t.notes.add(st.history, st.messages, goal, st.notice.Warning, budget)
	if notesErr != nil {
		return notesErr
	}
	if !noticeSent {
		st.notice.Notice = ""
	}
	return nil
}

func (t *turn) projectHistory(history []store.Message) ([]provider.Message, error) {
	messages := make([]provider.Message, len(history))
	for i, m := range history {
		native, projectionErr := projectProviderData(m.ProviderData, t.config.Provider, t.config.Model)
		if projectionErr != nil {
			return nil, projectionErr
		}
		projected, mediaErr := projectHistoryMedia(t.config, m)
		if mediaErr != nil {
			return nil, mediaErr
		}
		text, images, audio := projected.Text, projected.Images, projected.Audio
		if m.Role == "user" {
			text += contextmanager.OwnerNotes(m)
		}
		messages[i] = provider.Message{Role: m.Role, Text: text, ToolCallID: m.ToolCallID, ToolName: m.ToolName, Arguments: m.Arguments, ProviderData: native, Images: images, Audio: audio,
			Owner: m.Role == "user" && contextmanager.FromOwner(m.Source)}
	}
	return messages, nil
}

func (t *turn) ask(st *stepState) (phaseOutcome, error) {
	// The provider allows the native calls of the last response next. A
	// message that came while the request was built is read before that.
	if t.nativeRequested {
		steered, steerErr := t.e.taskSteering(t.ctx, t.id, t.run, t.inputKey, t.facts, &t.route)
		if steerErr == nil && !steered && t.next != nil {
			steered, steerErr = t.next(t.ctx, t.run, false)
		}
		if steerErr != nil {
			return phaseContinue, steerErr
		}
		t.nativeRequested = false
		if steered {
			return phaseNext, nil
		}
	}
	goalID, goalErr := t.e.GoalUsageTarget(t.ctx, t.id)
	if goalErr != nil {
		return phaseContinue, goalErr
	}
	if goalID != "" && goalID != t.countedGoal {
		t.countedGoal = goalID
		if err := t.e.countGoalTurn(context.WithoutCancel(t.ctx), t.id, goalID); err != nil {
			return phaseContinue, err
		}
	}
	st.goalID = goalID
	st.modelStarted = time.Now()
	st.req = provider.Request{Provider: t.config.Provider, Model: t.config.Model, Thinking: t.config.Thinking, CacheRetention: t.config.CacheRetention, System: st.system, Messages: st.messages, Conversation: t.id, ContextWindow: t.config.ContextWindow}
	if len(t.config.NativeTools) > 0 {
		e, ctx, id, run := t.e, t.ctx, t.id, t.run
		st.req.Native = &provider.NativeTools{Names: t.config.NativeTools, Record: func(m provider.Message) error {
			rows := []store.Message{nativeToolRow(m, run)}
			ids, err := e.Store.AppendBatch(context.WithoutCancel(ctx), id, rows)
			if err == nil {
				e.observeMessages(id, run, withIDs(rows, ids))
			}
			return err
		}}
	}
	result, callErr := t.e.Provider.Complete(t.ctx, st.req)
	modelDetail := t.config.Provider + "/" + t.config.Model
	if result.ServedModel != "" {
		modelDetail += "→" + result.ServedModel
	}
	if u := result.Usage; callErr == nil && u != nil {
		modelDetail += fmt.Sprintf(" in=%d out=%d", u.Input, u.Output)
		// Cache counts come from any provider that reports them; zero means not reported.
		if u.CacheRead+u.CacheWrite > 0 {
			modelDetail += fmt.Sprintf(" cache_read=%d cache_write=%d", u.CacheRead, u.CacheWrite)
		}
	}
	if callErr != nil {
		modelDetail += " error: " + clipText(callErr.Error(), 512)
	}
	t.e.recordRunEvent(t.ctx, t.run, t.id, "model", modelDetail, st.modelStarted, runEventStatus(callErr))
	if callErr != nil && provider.ContextOverflow(callErr) && t.e.Context != nil && (!t.overflowRetried || t.resident != nil && t.resident.retryText(t, st.notice)) {
		// The provider counted more than the estimate: compact once and send
		// the request again in the same step. A Resident may need a second retry
		// (retryText).
		t.overflowErr, t.overflowRetried = callErr, true
		if t.resident != nil {
			t.resident.overflow(st.notice)
			// The retry's BuildOverflowStep folds; nothing is accepted until a step is.
			return phaseRetry, nil
		}
		// The rejected request must not stay in memory while the summary is made.
		baseSystem := st.baseSystem
		*st = stepState{}
		compactStarted := time.Now()
		_, compactErr := t.e.Context.CompactOverflow(t.ctx, t.id, baseSystem)
		t.e.recordRunEvent(t.ctx, t.run, t.id, "host", "overflow-compaction", compactStarted, runEventStatus(compactErr))
		if compactErr != nil {
			t.failure = contextFailure(compactErr, store.FailureContextCompaction)
			return phaseContinue, errors.Join(callErr, compactErr)
		}
		return phaseRetry, nil
	}
	if callErr != nil {
		if t.overflowErr != nil {
			callErr = errors.Join(t.overflowErr, callErr)
		}
		t.failure = store.FailureModelProvider
		return phaseContinue, callErr
	}
	st.result = result
	return phaseContinue, nil
}

func (t *turn) settle(st *stepState) (phaseOutcome, error) {
	if accountErr := t.e.AccountGoalUsage(context.WithoutCancel(t.ctx), t.id, st.goalID, st.result.Usage); accountErr != nil {
		return phaseContinue, accountErr
	}
	if t.e.Context != nil && t.resident == nil {
		if err := t.e.Context.Delivered(context.WithoutCancel(t.ctx), t.id, st.notice); err != nil {
			return phaseContinue, err
		}
	}
	if err := t.ctx.Err(); err != nil {
		return phaseContinue, err
	}
	// A stopping Resident keeps this completion, takes no steering or goal
	// continuation, and ends at the next step top.
	stopping := false
	if t.resident != nil {
		var err error
		if stopping, err = t.resident.stopping(t); err != nil {
			return phaseContinue, err
		}
	}
	if !stopping {
		taskSteered, steerErr := t.e.taskSteering(t.ctx, t.id, t.run, t.inputKey, t.facts, &t.route)
		if steerErr != nil {
			return phaseContinue, steerErr
		}
		if taskSteered {
			return phaseNext, nil
		}
	}
	st.answered = len(st.result.ToolCalls) == 0 && len(st.result.NativeRows) == 0
	st.continueGoal = false
	st.finalNote = ""
	st.stepLimit = false
	if st.answered && !stopping {
		var goalErr error
		st.continueGoal, _, goalErr = t.e.GoalContinuation(t.ctx, t.id)
		if goalErr != nil {
			return phaseContinue, goalErr
		}
		if st.continueGoal {
			awaiting, awaitErr := t.e.goalAwaitsWork(t.ctx, t.id)
			if awaitErr != nil {
				return phaseContinue, awaitErr
			}
			switch {
			case awaiting:
				st.continueGoal = false
			case st.step == t.steps-1:
				st.continueGoal = false
				st.stepLimit = true
			case t.textContinuations == goalTextContinuationLimit:
				st.continueGoal = false
				st.finalNote = goalContinuationLimitNote
			}
		}
	}
	if t.next != nil && !stopping {
		steered, err := t.next(t.ctx, t.run, st.answered && !st.continueGoal)
		if err != nil {
			return phaseContinue, err
		}
		if steered {
			// No tool has been admitted. Discard this stale completion rather
			// than executing effects or publishing an answer without new input.
			return phaseNext, nil
		}
	}
	if err := t.ctx.Err(); err != nil {
		return phaseContinue, err
	}
	if t.resident != nil {
		if err := t.resident.recordUsage(t, st); err != nil {
			return phaseContinue, err
		}
	}
	st.assistant = store.Message{Role: "assistant", Text: st.result.Text, ProviderData: st.result.ProviderData, Source: assistantSource, RunID: t.run}
	if st.result.Text != "" {
		t.lastText = st.result.Text
	}
	return phaseContinue, nil
}

func (t *turn) answer(st *stepState) (string, phaseOutcome, error) {
	if st.continueGoal {
		t.textContinuations++
		cue, cueErr := t.e.goalContinuationText(t.ctx, t.id, t.textContinuations)
		if cueErr != nil {
			return "", phaseContinue, cueErr
		}
		cueSource := store.Source{Kind: "host", Event: "goal-continuation"}
		var err error
		if cue, err = t.e.withEventNote(t.ctx, cue, t.route, cueSource); err != nil {
			return "", phaseContinue, err
		}
		continuation := []store.Message{st.assistant, {Role: "user", Text: cue, Source: cueSource, RunID: t.run}}
		ids, stored, cueErr := t.e.appendGoalCue(t.ctx, t.id, continuation, st.notice.Accept)
		if cueErr != nil {
			return "", phaseContinue, cueErr
		}
		if stored {
			t.overflowErr = nil
			t.e.observeMessages(t.id, t.run, withIDs(continuation, ids))
			return "", phaseNext, nil
		}
		// The run ends like one without a goal; its intake is still open.
		if t.next != nil {
			steered, nextErr := t.next(t.ctx, t.run, true)
			if nextErr != nil {
				return "", phaseContinue, nextErr
			}
			if steered {
				return "", phaseNext, nil
			}
		}
	}
	if st.stepLimit {
		st.finalNote = t.e.suspendGoalAtStepLimit(context.WithoutCancel(t.ctx), t.id, t.steps)
	}
	if st.finalNote != "" {
		st.assistant.Text = withHostNote(st.result.Text, st.finalNote)
		if err := t.e.recordHostStop(t.ctx, t.run, t.id, st.finalNote); err != nil {
			return "", phaseContinue, err
		}
	}
	runNotice := replyNotice(t.route, st.assistant.Text)
	var err error
	if st.assistant.ID, err = t.e.Store.CompleteRun(t.ctx, t.run, st.assistant, runNotice == NoticeReply, st.notice.Accept); err != nil {
		return "", phaseContinue, err
	}
	t.finished = true
	t.e.observeMessages(t.id, t.run, []store.Message{st.assistant})
	t.e.observeRun(t.ctx, EventRunFinished, t.id, t.run, "completed", runNotice)
	if t.resident != nil {
		t.resident.completed(t, st)
	}
	text := st.assistant.Text
	*st = stepState{} // reflection can wait for another conversation's
	t.e.maybeReflect(context.WithoutCancel(t.ctx), t.id)
	return text, phaseDone, nil
}
