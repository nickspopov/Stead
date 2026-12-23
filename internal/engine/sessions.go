package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

// ConfigureSessions installs one home-scoped catalog backed by the existing
// conversation store. Managed roots use this catalog as model/cwd authority;
// subagents continue to use their existing task-owned selection records.
func (e *Engine) ConfigureSessions() error {
	if e.Store == nil {
		return errors.New("sessions: conversation store unavailable")
	}
	service, err := sessions.New(sessions.Config{Store: e.Store,
		Resolve: e.resolveSessionSelection, BeforeDelete: e.refuseOpenReminders, Cleanup: e.cleanupSession})
	if err != nil {
		return err
	}
	e.Sessions = service
	return nil
}

func (e *Engine) resolveSessionSelection(ctx context.Context, requested sessions.Selection) (sessions.Selection, error) {
	provider, model, thinking := e.DefaultModel()
	selected := sessions.Selection{Provider: provider, Model: model, Thinking: thinking}
	if requested.Model != "" || requested.Provider != "" {
		if requested.Model == "" {
			return selected, errors.New("sessions: provider requires model")
		}
		selector := requested.Model
		if requested.Provider != "" {
			if strings.Contains(selector, "/") {
				return selected, errors.New("sessions: choose provider plus bare model, or model provider/model selector")
			}
			selector = requested.Provider + "/" + selector
		}
		if e.ResolveModel == nil {
			return selected, errors.New("sessions: model catalog unavailable")
		}
		var err error
		selected.Provider, selected.Model, err = e.ResolveModel(ctx, selector)
		if err != nil {
			return selected, err
		}
	}
	if requested.Thinking != "" {
		selected.Thinking = requested.Thinking
	}
	if e.ValidateModel == nil {
		return selected, errors.New("sessions: model validation unavailable")
	}
	if err := e.ValidateModel(ctx, selected.Provider, selected.Model, selected.Thinking); err != nil {
		return selected, err
	}
	return selected, nil
}

// RootSessionConfig distinguishes unmanaged legacy conversations from managed
// roots, and denies deleted/deleting roots instead of falling back to defaults.
func (e *Engine) RootSessionConfig(ctx context.Context, id string) (sessions.Session, bool, error) {
	if e.Sessions == nil {
		return sessions.Session{}, false, nil
	}
	item, err := e.Sessions.RequireActive(ctx, id)
	if errors.Is(err, sessions.ErrNotFound) {
		return sessions.Session{}, false, nil
	}
	if err != nil {
		return sessions.Session{}, true, err
	}
	return item, true, nil
}

// RequireSessionAdmission must be checked after acquiring the conversation gate,
// not just before waiting for it. Cleanup cancels first and waits for that gate;
// a late waiter then observes the durable deleting/deleted record and cannot run.
func (e *Engine) RequireSessionAdmission(ctx context.Context, id string) error {
	if store.IsArchive(id) {
		return errors.New("imported history is read-only")
	}
	e.mu.Lock()
	closed := e.closed
	e.mu.Unlock()
	if closed {
		return errors.New("engine is closed")
	}
	if e.Tasks != nil {
		if err := e.Tasks.RequireActive(ctx, id); err != nil {
			return err
		}
	}
	if e.Store != nil {
		if _, err := e.ResidentEpoch(ctx, id); err != nil {
			return err
		}
		if e.Tasks != nil {
			if err := e.Tasks.RequireCurrentFence(ctx, id); err != nil {
				return err
			}
		}
	}
	_, _, err := e.RootSessionConfig(ctx, id)
	return err
}

// RootSessionPeers is a Store/catalog-only callback for tasks.RootPeers. The
// task service must first verify that neither ID is a child, outside its tx.
func (e *Engine) RootSessionPeers(ctx context.Context, left, right string) (bool, error) {
	if e.Store == nil || left == "" || right == "" || left == right {
		return false, nil
	}
	for _, id := range []string{left, right} {
		if err := e.RequireSessionAdmission(ctx, id); err != nil {
			if errors.Is(err, ErrResidentOff) || errors.Is(err, sessions.ErrDeleting) || errors.Is(err, sessions.ErrDeleted) {
				return false, nil
			}
			return false, err
		}
		if _, err := e.Store.RecentMessages(ctx, id, 1); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
	}
	return true, nil
}

// ListRootSessionPeers supplies same-home candidates; tasks must exclude children
// using its own graph. It must not treat absence from the managed catalog as an
// unknown root: pre-V2 conversations remain valid and are never imported/copied.
func (e *Engine) ListRootSessionPeers(ctx context.Context, viewer string) ([]string, error) {
	if e.Store == nil {
		return nil, errors.New("sessions: conversation store unavailable")
	}
	if err := e.RequireSessionAdmission(ctx, viewer); err != nil {
		return nil, err
	}
	if _, err := e.Store.RecentMessages(ctx, viewer, 1); err != nil {
		return nil, err
	}
	candidates, err := e.Store.ListConversations(ctx)
	if err != nil {
		return nil, err
	}
	peers := []string{}
	for _, id := range candidates {
		if id == viewer {
			continue
		}
		allowed, err := e.RootSessionPeers(ctx, viewer, id)
		if err != nil {
			return nil, err
		}
		if allowed {
			peers = append(peers, id)
		}
	}
	return peers, nil
}

var errNotRoot = errors.New("sessions: lifecycle operations require a root conversation")

func (e *Engine) requireRootSessionCaller(ctx context.Context, caller string) error {
	if caller == "" {
		return errors.New("sessions: current conversation required")
	}
	if e.Tasks == nil {
		return errors.New("sessions: family authorization unavailable")
	}
	_, isChild, err := e.Tasks.Parent(ctx, caller)
	if err != nil {
		return err
	}
	if isChild {
		return errNotRoot
	}
	if err = e.RequireSessionAdmission(ctx, caller); err != nil {
		return err
	}
	// The absence of a task row alone does not authenticate an arbitrary ID.
	_, err = e.Store.RecentMessages(ctx, caller, 1)
	return err
}

func (e *Engine) sessionCapability(ctx context.Context, caller, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.Sessions == nil {
		return nil, errors.New("sessions: service unavailable")
	}
	if err := e.requireRootSessionCaller(ctx, caller); err != nil {
		return nil, err
	}
	var a struct {
		ID             string `json:"id"`
		Name           string `json:"name"`
		Provider       string `json:"provider"`
		Model          string `json:"model"`
		Thinking       string `json:"thinking"`
		CWD            string `json:"cwd"`
		Prompt         string `json:"prompt"`
		Background     bool   `json:"background"`
		IncludeDeleted bool   `json:"include_deleted"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&a); err != nil {
		return nil, argumentError{err}
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("sessions: trailing arguments")
	}
	var value any
	var err error
	switch method {
	case "sessions.create":
		if a.Prompt != "" && e.Tasks == nil {
			return nil, errors.New("sessions: prompt admission unavailable")
		}
		parentConfig, configErr := e.modelConfig(ctx, caller)
		if configErr != nil {
			return nil, configErr
		}
		if a.Model == "" && a.Provider == "" {
			a.Provider, a.Model = parentConfig.Provider, parentConfig.Model
		}
		if a.Thinking == "" {
			a.Thinking = parentConfig.Thinking
		}
		if a.CWD == "" {
			a.CWD = parentConfig.WorkingDirectory
		}
		creator := ""
		if a.Prompt != "" {
			if creator, err = e.SenderName(ctx, caller); err != nil {
				return nil, err
			}
		}
		var item sessions.Session
		item, err = e.Sessions.Create(ctx, sessions.CreateOptions{CreatorID: caller, Name: a.Name, Provider: a.Provider, Model: a.Model, Thinking: a.Thinking, CWD: a.CWD, Background: a.Background})
		if err == nil && a.Prompt != "" {
			receipt, admitErr := e.Tasks.Enqueue(ctx, item.ID, "session-create:"+item.ID, labelled("[agent-message from peer:"+creator+"]", a.Prompt), store.Source{Kind: "agent", ID: caller, Name: creator, Relation: "peer"})
			if admitErr != nil {
				return nil, fmt.Errorf("sessions: created %s but prompt admission failed: %w", item.ID, admitErr)
			}
			value = map[string]any{"session": item, "admission": receipt}
		} else {
			value = map[string]any{"session": item}
		}
	case "sessions.list":
		value, err = e.Sessions.List(ctx, a.IncludeDeleted)
	case "sessions.get":
		value, err = e.Sessions.Get(ctx, a.ID)
	case "sessions.rename":
		if err = e.authorizeRootSessionMutation(ctx, caller, a.ID, true); err != nil {
			return nil, err
		}
		value, err = e.Sessions.Rename(ctx, a.ID, a.Name)
	case "sessions.delete":
		if a.ID == caller {
			return nil, errors.New("sessions: delete the current session from another root or the owner operator; synchronous self-deletion is not supported")
		}
		if err = e.authorizeRootSessionMutation(ctx, caller, a.ID, false); err != nil {
			return nil, err
		}
		value, err = e.Sessions.Delete(ctx, a.ID)
	default:
		return nil, errors.New("sessions: unknown capability")
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

func (e *Engine) authorizeRootSessionMutation(ctx context.Context, caller, target string, allowSelf bool) error {
	item, err := e.Sessions.Get(ctx, target)
	if err != nil {
		return err
	}
	if allowSelf && caller == target {
		return nil
	}
	if item.CreatorID == "" || item.CreatorID != caller {
		return errors.New("sessions: mutation requires the creating root; operator-created or foreign roots require owner control")
	}
	return nil
}

// cleanupSession is retried explicitly by Delete. It does not erase task-owned
// descendant histories, replay model work, or stop intentionally persistent shells.
func (e *Engine) cleanupSession(ctx context.Context, id string) error {
	if e.Tasks != nil {
		if err := e.Tasks.CancelConversation(ctx, id); err != nil {
			return err
		}
	}
	// Stop and drain the root before enumerating children. Otherwise an active
	// root could spawn another child after our snapshot but before cancellation.
	if err := e.Cancel(id); err != nil {
		return err
	}
	if err := e.closeSessionKernel(ctx, id); err != nil {
		return err
	}
	if err := e.removeRequestDump(id); err != nil {
		return err
	}
	if e.Tasks == nil {
		return nil
	}
	jobs, err := e.Tasks.Jobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if job.ConversationID != id {
			continue
		}
		if err = e.Tasks.CancelJob(ctx, job.ID); err != nil {
			return err
		}
	}
	if err = e.Tasks.CancelConversation(ctx, id); err != nil {
		return err
	}
	children, err := e.Tasks.Collect(ctx, id)
	if err != nil {
		return err
	}
	for _, child := range children {
		// Task cancellation marks the whole subtree before cancelling contexts,
		// fencing further spawns under those children.
		if err = e.Tasks.Cancel(ctx, id, child.ID); err != nil {
			return err
		}
	}
	ids := []string{id}
	for i := 0; i < len(ids); i++ {
		children, err := e.Tasks.Collect(ctx, ids[i])
		if err != nil {
			return err
		}
		for _, child := range children {
			ids = append(ids, child.ID)
		}
	}
	for _, conversation := range ids[1:] {
		if err = e.Cancel(conversation); err != nil {
			return err
		}
		if err = e.closeSessionKernel(ctx, conversation); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) closeSessionKernel(ctx context.Context, id string) error {
	s := e.get(id)
	if err := e.awaitGate(ctx, s); err != nil {
		return err
	}
	defer func() { <-s.gate }()
	return e.closeKernel(s)
}

// DeleteAgentConversation is the task service's post-tombstone cleanup callback.
// Tasks owns the lifecycle fence; this hook never recurses into Tasks.Delete.
func (e *Engine) DeleteAgentConversation(ctx context.Context, id string) error {
	if e.Store == nil || e.Tasks == nil {
		return errors.New("sessions: child cleanup services unavailable")
	}
	_, child, err := e.Tasks.Parent(ctx, id)
	if err != nil {
		return err
	}
	if !child {
		return errors.New("sessions: child cleanup cannot delete a root")
	}
	if err = e.Tasks.RequireActive(ctx, id); !errors.Is(err, tasks.ErrRecipientCancelled) {
		if err != nil {
			return err
		}
		return errors.New("sessions: child must be durably deleted before history cleanup")
	}
	// A completed purge has already drained work. Do not run stop hooks that
	// require a conversation or recreate session state on an idempotent retry.
	if _, err = e.Store.Messages(ctx, id); errors.Is(err, store.ErrNotFound) {
		return e.removeRequestDump(id)
	} else if err != nil {
		return err
	}
	if err = e.Cancel(id); err != nil {
		return err
	}
	if err = e.closeSessionKernel(ctx, id); err != nil {
		return err
	}
	s := e.get(id)
	s.eventMu.Lock()
	defer s.eventMu.Unlock()
	// A concurrent cleanup may have committed while this caller drained.
	err = e.Store.PurgeConversation(ctx, id)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return e.removeRequestDump(id)
}

func init() {
	registerCapabilities(
		Capability{"sessions.create", "Create a named independent root with selected model/cwd; optional prompt is durable admission, not completion.", map[string]string{"name": "unique root name", "provider": "optional provider with bare model", "model": "optional provider/model selector", "thinking": "optional reasoning level", "cwd": "optional absolute existing directory", "prompt": "optional first prompt", "background": "optional boolean; start in Background without owner notifications or attention"}},
		Capability{"sessions.list", "List managed root session metadata; no transcript copying.", map[string]string{"include_deleted": "optional boolean, default false; when the catalog is full the longest deleted are left out, sessions.get still finds them"}},
		Capability{"sessions.get", "Inspect one managed root or deleted-ID tombstone.", map[string]string{"id": "root session ID"}},
		Capability{"sessions.rename", "Rename a managed root without changing its identity/history.", map[string]string{"id": "root session ID", "name": "unique root name"}},
		Capability{"sessions.delete", "Cancel and purge another root's history/state; persistent shells survive. Refused while it has open reminders for the owner. Current session deletion requires another root/operator.", map[string]string{"id": "root session ID"}},
	)
}

// removeRequestDump deletes the conversation's last provider request file; absence is success.
func (e *Engine) removeRequestDump(id string) error {
	path := provider.RequestDumpPath(e.Config.RequestDumps, id)
	if e.Config.RequestDumps == "" || path == "" {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
