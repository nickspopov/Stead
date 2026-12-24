package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/nickspopov/stead/internal/harness"
)

type engineHarnessSkills struct{ engine *Engine }

func (s engineHarnessSkills) ValidateReference(ctx context.Context, reference string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.engine.Skills == nil {
		return errors.New("harness: installed skill service unavailable")
	}
	_, err := s.engine.Skills.Read(reference)
	return err
}

func strictHarnessJSON(raw []byte, target any) error {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("harness: JSON object required")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return errors.New("harness: exactly one JSON object required")
	}
	return nil
}

// ConfigureHarness binds operational state to existing daemon authorities. Call
// once during startup, before concurrent capability calls or context assembly.
func (e *Engine) ConfigureHarness() error {
	if e.Store == nil {
		return errors.New("harness: store required")
	}
	if e.Harness != nil {
		return nil
	}
	service, err := harness.New(e.Store, engineHarnessSkills{e})
	if err != nil {
		return err
	}
	e.Harness = service
	return nil
}

// The caller supplies the authenticated session ID. Arguments cannot override it.
// userRequested/achieved/approved are agent assertions, NOT separate permission
// proofs; owner-only goal creation remains host/prompt policy.
func (e *Engine) harnessCapability(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.Harness == nil {
		return nil, errors.New("harness unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var a struct {
		Global          bool          `json:"global"`
		ID              string        `json:"id"`
		Entry           harness.Entry `json:"entry"`
		ExpectedVersion int           `json:"expected_version"`
		Query           string        `json:"query"`
		Kind            harness.Kind  `json:"kind"`
		Limit           int           `json:"limit"`
		Objective       string        `json:"objective"`
		TokenBudget     int64         `json:"token_budget"`
		UserRequested   bool          `json:"user_requested"`
		Achieved        bool          `json:"achieved"`
	}
	if err := strictHarnessJSON(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	// Goal mutations never target the shared scope.
	if strings.HasPrefix(method, "goals.") && a.Global {
		return nil, errors.New("harness: goals are session-local")
	}
	view, err := e.Harness.View(id, a.Global)
	if err != nil {
		return nil, err
	}
	var value any
	switch method {
	case "harness.create":
		value, err = view.Create(ctx, a.Entry)
	case "harness.get":
		value, err = view.Get(ctx, a.ID)
	case "harness.list":
		value, err = view.List(ctx)
	case "harness.update":
		value, err = view.Update(ctx, a.Entry, a.ExpectedVersion)
	case "harness.delete":
		err = view.Delete(ctx, a.ID, a.ExpectedVersion)
		value = "deleted"
	case "harness.search":
		if a.Limit == 0 {
			a.Limit = 10
		}
		value, err = view.Search(ctx, a.Query, a.Kind, a.Limit)
	case "harness.overview":
		if a.Limit == 0 {
			a.Limit = 20
		}
		value, err = view.Overview(ctx, a.Limit)
	case "goals.create":
		value, err = e.createGoal(ctx, id, a.Objective, a.TokenBudget, a.UserRequested)
	case "goals.get":
		value, err = e.getGoal(ctx, id)
	case "goals.complete":
		value, err = e.completeGoal(ctx, id, a.Achieved)
	case "goals.pause", "goals.resume":
		if !a.UserRequested {
			return nil, errors.New("harness: goal pause/resume requires an explicit owner request")
		}
		goal, readErr := view.GoalGet(ctx)
		if readErr != nil {
			return nil, readErr
		}
		if goal == nil {
			return nil, harness.ErrNotFound
		}
		if goal.Status != "active" {
			return nil, harness.ErrConflict
		}
		if method == "goals.pause" {
			err = e.SuspendGoal(ctx, id, suspendedByOwner)
		} else {
			err = e.ResumeGoal(ctx, id)
		}
		if err == nil {
			value, err = e.GoalPrompt(ctx, id)
		}
	case "goals.clear":
		value, err = e.clearGoal(ctx, id, a.UserRequested)
	default:
		return nil, fmt.Errorf("unknown harness operation %q", method)
	}
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(method, "goals.") && method != "goals.get" {
		e.goalsChanged(id)
	}
	return json.Marshal(value)
}

func init() {
	registerCapabilities(
		Capability{"harness.create", "Create a scoped operational prompt/subagent entry or installed-skill reference. A subagent entry is a reusable role for agents.spawn role=ID. Durable facts use memory.write.", map[string]string{"entry": "typed entry object {id,kind,title,content,path,skillReference}; subagent adds optional model (provider/model), thinking, cwd (absolute), memory (full|none), cacheRetention (none|short|long) and uses content as the child's standing brief", "global": "bool; defaults false/current session"}},
		Capability{"harness.get", "Read one entry in the current or explicitly agent-shared scope.", map[string]string{"id": "entry ID", "global": "bool"}},
		Capability{"harness.list", "List entries in one scope; cannot read another session.", map[string]string{"global": "bool"}},
		Capability{"harness.update", "Replace a scoped entry only at its expected version.", map[string]string{"entry": "complete typed entry", "expected_version": "current positive version", "global": "bool"}},
		Capability{"harness.delete", "Delete one scoped entry with version checking.", map[string]string{"id": "entry ID", "expected_version": "current positive version", "global": "bool"}},
		Capability{"harness.search", "Search one scope, optionally by kind.", map[string]string{"query": "nonempty text", "kind": "prompt/subagent/skill or omitted", "limit": "1..100; default 10", "global": "bool"}},
		Capability{"harness.overview", "Bounded scoped entry metadata summary.", map[string]string{"limit": "1..100; default 20", "global": "bool"}},
		Capability{"goals.create", "Create a session goal ONLY after an explicit owner request. user_requested is an assertion, not proof of authorization.", map[string]string{"objective": "requested objective", "token_budget": "nonnegative actual budget or zero; it counts the model requests of this session, not a model that a native claude CLI tool such as WebSearch uses inside its own call", "user_requested": "true only after explicit owner request"}},
		Capability{"goals.get", "Read the current session goal and actual host-accounted usage counters.", map[string]string{}},
		Capability{"goals.pause", "Pause autonomous goal continuation only after an explicit owner request; preserve counters and budget uncertainty.", map[string]string{"user_requested": "true only after explicit owner request"}},
		Capability{"goals.resume", "Resume paused goal continuation only after an explicit owner request; does not reset counters or bypass exhausted/unknown budget.", map[string]string{"user_requested": "true only after explicit owner request"}},
		Capability{"goals.clear", "Cancel the active goal after an explicit owner request, retaining objective/counters without marking achievement.", map[string]string{"user_requested": "true only after explicit owner request"}},
		Capability{"goals.complete", "Complete the session goal only when its objective is fully achieved.", map[string]string{"achieved": "true only when objective achieved"}},
	)
}
