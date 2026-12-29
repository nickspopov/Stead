package engine

import (
	"encoding/json"
	"errors"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

type residentTurn struct {
	state store.ResidentState
	// memoryPinned is set once the first step decided whether to rebase the
	// Resident's memory snapshot.
	memoryPinned   bool
	rejectedTokens int
	// rejectedText is the text part of rejectedTokens; textRetried is set once
	// a second overflow retry was granted.
	rejectedText int
	textRetried  bool
	prepared     bool
	candidate    *residentWarm
	authorSystem string
}

func admitResident(t *turn, incomingEpoch int64) (*residentTurn, error) {
	state, residentErr := t.e.Store.Resident(t.ctx, t.id)
	if residentErr == nil {
		if incomingEpoch != 0 && (state.Mode != store.ResidentOn || incomingEpoch != state.Epoch) {
			return nil, input.ErrResidentFenced
		}
		if state.Mode != store.ResidentOn {
			return nil, ErrResidentOff
		}
		if t.e.Context == nil {
			return nil, errors.New("the Resident needs Stead's context manager")
		}
		return &residentTurn{state: state}, nil
	}
	if !errors.Is(residentErr, store.ErrNotFound) {
		return nil, residentErr
	}
	if incomingEpoch != 0 {
		return nil, input.ErrResidentFenced
	}
	return nil, nil
}

func (r *residentTurn) reconcileIdle(t *turn) {
	if t.e.Memory != nil {
		// What changed while idle stands before the input. The first step
		// reconciles again, so it retries and reports a failure here.
		_ = t.e.reconcileMemory(t.ctx, t.id, "", nil)
	}
}

func (r *residentTurn) startRun(t *turn, m store.Message) (string, int64, error) {
	return t.e.Store.StartResidentRunMessage(t.ctx, t.id, m, t.inputKey, r.state.Epoch, r.state.Settings.AutoReply)
}

func (r *residentTurn) startError(err error, incomingEpoch int64) error {
	if errors.Is(err, store.ErrResidentNotOn) {
		if incomingEpoch != 0 {
			return input.ErrResidentFenced
		}
		return ErrResidentOff
	}
	return err
}

func (r *residentTurn) prompt(t *turn) (string, error) {
	live, author, err := t.e.residentPrompts(t.ctx, t.id, t.config, r.state.Settings)
	if err != nil {
		return "", err
	}
	r.authorSystem = author
	return live, nil
}

func (r *residentTurn) requireEpoch(t *turn) error {
	return t.e.RequireResidentEpoch(t.ctx, t.id, r.state.Epoch)
}

func (r *residentTurn) reconcileMemory(t *turn) error {
	if t.e.Memory == nil {
		return nil
	}
	var start *memoryStart
	if !r.memoryPinned {
		start = &memoryStart{prefix: memoryPrefix(t.config, t.runSystem)}
		var err error
		if start.cold, err = t.e.residentCacheCold(t.ctx, t.id, t.config, time.Now()); err != nil {
			return err
		}
	}
	if err := t.e.reconcileMemory(t.ctx, t.id, t.run, start); err != nil {
		return err
	}
	r.memoryPinned = true
	return nil
}

func (r *residentTurn) routingNote(t *turn) (string, map[string]json.RawMessage, error) {
	return t.e.ResidentRoutingNote(t.ctx, t.id, r.state.Epoch)
}

func (r *residentTurn) buildContext(t *turn, baseSystem, stepSuffix string) (contextmanager.Assembly, error) {
	authorBase := r.authorSystem + stepSuffix
	build := func() (contextmanager.Assembly, error) {
		buildStarted := time.Now()
		var a contextmanager.Assembly
		var err error
		if t.overflowErr != nil {
			a, err = t.e.Context.BuildOverflowStepWithAuthor(t.ctx, t.id, baseSystem, authorBase, r.state.Settings, r.rejectedTokens)
		} else {
			a, err = t.e.Context.BuildStepWithAuthor(t.ctx, t.id, baseSystem, authorBase, r.state.Settings)
		}
		t.e.recordRunEvent(t.ctx, t.run, t.id, "host", "context-build", buildStarted, runEventStatus(err))
		return a, err
	}
	assembly, buildErr := build()
	if buildErr == nil && t.e.Memory != nil {
		for attempt := 0; ; attempt++ {
			rebuild, memErr := t.e.reconcileBuiltMemory(t.ctx, t.id, t.run, r.state.Epoch, assembly, attempt < maxResidentMemoryRebuilds)
			if memErr != nil {
				buildErr = memErr
				break
			}
			if !rebuild {
				break
			}
			if attempt >= maxResidentMemoryRebuilds {
				buildErr = errors.New("resident memory update did not settle after layout rebuild")
				break
			}
			assembly, buildErr = build()
			if buildErr != nil {
				break
			}
		}
	}
	return assembly, buildErr
}

func (r *residentTurn) overflow(notice contextmanager.Assembly) {
	r.rejectedText = notice.Manifest.Resolution.Tokens
	r.rejectedTokens = r.rejectedText + notice.Manifest.Budget.MediaTokens
}

// retryText grants one more retry when the provider also rejected an overflow
// retry that only left out optional images: the next one must shorten the text,
// or every later run would fail the same way.
func (r *residentTurn) retryText(t *turn, notice contextmanager.Assembly) bool {
	if t.overflowErr == nil || r.textRetried || notice.Manifest.Resolution.Tokens < r.rejectedText {
		return false
	}
	r.textRetried = true
	return true
}

func (r *residentTurn) stopping(t *turn) (bool, error) {
	if err := t.e.RequireResidentEpoch(t.ctx, t.id, r.state.Epoch); errors.Is(err, ErrResidentOff) {
		return true, nil
	} else if err != nil {
		return false, err
	}
	return false, nil
}

func (r *residentTurn) recordUsage(t *turn, st *stepState) error {
	u := st.result.Usage
	if u == nil {
		return nil
	}
	// Transient notes or another served model make the count true for
	// this request only: shown, but not reused as an anchor.
	model := t.config.Provider + "/" + t.config.Model
	if t.notes.size(st.history) != 0 || st.result.ServedModel != "" && st.result.ServedModel != t.config.Model {
		model = ""
	}
	return st.notice.RecordResidentUsage(t.id, model, int(u.Input+u.CacheRead+u.CacheWrite))
}

func (r *residentTurn) completed(t *turn, st *stepState) {
	r.prepared = true
	if len(st.routingAccept) == 0 && t.notes.size(st.history) == 0 {
		r.candidate = t.e.warmCandidate(st.req, st.result, st.modelStarted, r.state, st.notice.Manifest.MemoryBase, st.notice.Notes, t.runSystem)
	}
}

func (r *residentTurn) completedAtLimit() {
	r.prepared = true
}

func (r *residentTurn) handOffLocked(t *turn, startConvGen, startDefGen uint64, inherited bool) func() {
	if !r.prepared {
		return nil
	}
	prepare := t.e.handOffLocked(t.ctx, t.id, t.s, r.state.Epoch, t.config)
	if prepare != nil && r.candidate != nil &&
		t.s.selectionGen == startConvGen && (!inherited || t.e.defaultSelectionGen == startDefGen) {
		r.candidate.inherited = inherited
		t.e.warm = r.candidate
		t.s.warmReason = ""
	}
	return prepare
}
