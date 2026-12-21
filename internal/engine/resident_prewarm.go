package engine

import (
	"context"
	"errors"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// One Resident per engine. Keep only the original, accepted request in RAM.
// A restart or sleep past the safety margin never triggers a cold replay.
type residentWarm struct {
	req                            provider.Request
	at                             time.Time
	state                          store.ResidentState
	revision, notes, base, binding string
	cached                         int64
	inherited                      bool
	cancel                         context.CancelFunc
}

func (w *residentWarm) matchesConfig(cfg Config) bool {
	return cfg.Provider == w.req.Provider && cfg.Model == w.req.Model && cfg.Thinking == w.req.Thinking && cfg.CacheRetention == w.req.CacheRetention
}

func (w *residentWarm) fresh(now time.Time) bool {
	return !now.Before(w.at) && now.Before(w.at.Add(55*time.Minute))
}

func (w *residentWarm) due() time.Time {
	return w.at.Add(time.Duration(w.state.Settings.PrewarmMinutes) * time.Minute)
}

func (e *Engine) prewarmRoute(p, model, retention string) string {
	if _, ok := e.Provider.(provider.Prewarmer); !ok || !provider.PrewarmSupportedModel(p, model) {
		return "unsupported"
	}
	if retention != "long" {
		return "retention_required"
	}
	return "available"
}

func (e *Engine) prewarmCapability(ctx context.Context, id, mode string) string {
	if mode == ResidentAbsent {
		return "unsupported"
	}
	cfg, err := e.modelConfig(ctx, id)
	if err != nil {
		return "unsupported"
	}
	return e.prewarmRoute(cfg.Provider, cfg.Model, cfg.CacheRetention)
}

func (e *Engine) warmCandidate(req provider.Request, result provider.Result, at time.Time, state store.ResidentState, revision, notes, base string) *residentWarm {
	if state.Settings.PrewarmMinutes == 0 || state.Settings.PrewarmDailyLimit == 0 || e.Memory == nil || revision == "" {
		return nil
	}
	if result.Usage == nil || result.PrewarmBinding == "" || result.ServedModel != "" && result.ServedModel != req.Model ||
		e.prewarmRoute(req.Provider, req.Model, req.CacheRetention) != "available" {
		return nil
	}
	cached := result.Usage.CacheRead + result.Usage.CacheWrite
	// Avoid spending on a small shared tools prefix when the conversation itself was not cached.
	if cached < 4096 || result.Usage.Input > cached/10 {
		return nil
	}
	return &residentWarm{req: req, at: at.UTC(), state: state, revision: revision, notes: notes, base: base, cached: cached, binding: result.PrewarmBinding}
}

func (e *Engine) dropWarm(id string) { e.mu.Lock(); defer e.mu.Unlock(); e.dropWarmLocked(id) }
func (e *Engine) dropWarmLocked(id string) {
	if w := e.warm; w != nil && w.req.Conversation == id {
		if w.cancel != nil {
			w.cancel()
		}
		e.warm = nil
	}
	if s := e.sessions[id]; s != nil {
		s.warmReason = ""
	}
}

func (e *Engine) inspectPrewarm(ctx context.Context, state store.ResidentState, in *ResidentInspection) error {
	now := time.Now().UTC()
	usage, err := e.prewarmUsage(ctx, in.ID, now)
	if err != nil {
		return err
	}
	in.PrewarmUsage = usage
	in.PrewarmLimit = state.Settings.PrewarmDailyLimit
	in.Prewarm = e.prewarmCapability(ctx, in.ID, state.Mode)
	if in.Prewarm != "available" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.sessions[in.ID]
	switch {
	case state.Mode != store.ResidentOn:
		in.Prewarm = "off"
	case in.PrewarmLimit == 0:
		in.Prewarm = "disabled"
	case state.Settings.PrewarmMinutes == 0:
		in.Prewarm = "paused"
		in.PrewarmReason = "Interval paused"
	case e.warm != nil && e.warm.cancel != nil:
		in.Prewarm = "warming"
	case usage.Attempts >= int64(in.PrewarmLimit):
		in.Prewarm = "paused"
		in.PrewarmReason = "Daily limit reached"
	case e.warm != nil && e.warm.state == state && e.warm.fresh(now):
		in.Prewarm = "scheduled"
		due := e.warm.due()
		in.PrewarmNext = &due
	case s != nil && s.warmReason != "":
		in.Prewarm = "paused"
		in.PrewarmReason = s.warmReason
	default:
		in.Prewarm = "waiting"
	}
	return nil
}

// PrewarmResident checks one idle deadline. The daemon calls this on its maintenance
// tick. An unarmed profile performs no I/O. Wall time includes laptop sleep.
func (e *Engine) PrewarmResident(ctx context.Context) error {
	return e.prewarmResident(ctx, time.Now().UTC())
}

func (e *Engine) prewarmResident(ctx context.Context, now time.Time) error {
	e.mu.Lock()
	w := e.warm
	if w == nil || w.cancel != nil || e.closed || ctx.Err() != nil {
		e.mu.Unlock()
		return nil
	}
	id := w.req.Conversation
	s := e.sessions[id]
	if s == nil {
		e.warm = nil
		e.mu.Unlock()
		return nil
	}
	if !w.fresh(now) {
		e.warm = nil
		s.warmReason = "Cache window elapsed or clock changed"
		e.mu.Unlock()
		return nil
	}
	if now.Before(w.due()) {
		e.mu.Unlock()
		return nil
	}
	if s.waiting != 0 || e.stopping[id] != 0 {
		e.mu.Unlock()
		return nil
	}
	select {
	case s.gate <- struct{}{}:
	default:
		e.mu.Unlock()
		return nil
	}
	// Like fold preparation, this holds no kernel and yields to foreground work.
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	w.cancel = cancel
	s.prep, s.cancel = true, cancel
	e.mu.Unlock()
	reason := "Prefix changed; waiting for a new turn"
	defer func() {
		e.mu.Lock()
		if e.warm == w {
			if ctx.Err() != nil {
				reason = "Maintenance interrupted"
			}
			if reason != "" {
				e.warm = nil
			} else {
				w.at = now.UTC()
				w.cancel = nil
				s.warmHit = w.at
			}
			s.warmReason = reason
		}
		cancel()
		s.prep, s.cancel = false, nil
		<-s.gate
		e.mu.Unlock()
	}()
	cfg, err := e.modelConfig(ctx, id)
	if err != nil {
		return err
	}
	if !w.matchesConfig(cfg) {
		return nil
	}
	client, ok := e.Provider.(provider.Prewarmer)
	if !ok {
		return nil
	}
	// The prefix holds the pinned memory and notes, not the current ones:
	// commits since the turn arrive as later rows and leave it intact.
	cursor, found, err := e.Context.MemoryCursor(ctx, id)
	if err != nil || !found || cursor.Base != w.revision || cursor.Notes != w.notes {
		return err
	}
	base, err := e.residentPrompt(ctx, id, cfg, w.state.Settings)
	if err != nil || base != w.base {
		return err
	}
	var reserved PrewarmUsage
	err = e.HoldResidentStop(func() error {
		state, err := e.Store.Resident(ctx, id)
		if err != nil || state != w.state {
			return err
		}
		reserved, err = e.reservePrewarm(ctx, id, now, state.Settings.PrewarmDailyLimit)
		return err
	})
	if errors.Is(err, errPrewarmLimit) {
		// The board derives the limit from current UTC usage, not a stale reason.
		e.dropWarm(id)
		return nil
	}
	if err != nil {
		reason = "Could not reserve a cache request"
		return err
	}
	if reserved.Attempts == 0 {
		return nil
	}
	var usage *provider.Usage
	outcome := prewarmCancelled
	if ctx.Err() == nil {
		var u provider.Usage
		u, err = client.Prewarm(ctx, w.req, w.binding, w.at.Add(55*time.Minute))
		switch {
		case ctx.Err() != nil:
			reason = "Maintenance interrupted"
		case err != nil:
			outcome = prewarmError
			reason = "Request failed; waiting for a new turn"
		default:
			usage = &u
			if u.CacheWrite != 0 || u.CacheRead < w.cached || u.Output != 0 {
				outcome = prewarmMiss
				reason = "Prefix not fully cached; waiting for a new turn"
			} else {
				outcome = prewarmHit
				reason = ""
			}
		}
	}
	if saveErr := e.finishPrewarm(context.WithoutCancel(ctx), id, reserved, outcome, usage); saveErr != nil {
		reason = "Usage could not be recorded"
		return saveErr
	}
	return err
}
