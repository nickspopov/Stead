package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/emoji"
	"github.com/nickspopov/stead/internal/store"
)

// ResidentActionResult reports what one explicit action call did. Status is
// recorded for a local message (the durable row is the local publication),
// duplicate for a repeated identical call in the same cell (nothing is sent
// again), and otherwise the Slack transport's answer: queued, rejected,
// not_queued or unknown. Recorded or queued is not delivered.
type ResidentActionResult struct {
	ID        string  `json:"id"`
	Kind      string  `json:"kind"`
	Audience  string  `json:"audience"`
	To        int64   `json:"to,omitempty"`
	Status    string  `json:"status"`
	Error     string  `json:"error,omitempty"`
	Artifacts []int64 `json:"artifacts,omitempty"`
}

const maxReplyArtifacts = 4

// residentCell authenticates an explicit Resident action: caller is the
// Resident, it is On, and the calling cell belongs to a running run of
// caller admitted in the current epoch.
func (e *Engine) residentCell(ctx context.Context, caller, method string) (store.ResidentState, artifactCell, error) {
	cell, ok := ctx.Value(artifactCellKey{}).(artifactCell)
	if !ok {
		return store.ResidentState{}, cell, fmt.Errorf("%s requires an active Python cell", method)
	}
	state, err := e.Store.Resident(ctx, caller)
	if errors.Is(err, store.ErrNotFound) {
		return state, cell, fmt.Errorf("%s: only the Resident conversation can use it", method)
	}
	if err != nil {
		return state, cell, err
	}
	if state.Mode != store.ResidentOn {
		return state, cell, ErrResidentOff
	}
	runs, err := e.Store.RunSummaries(ctx, caller, []string{cell.runID})
	if err != nil {
		return state, cell, err
	}
	if len(runs) != 1 || runs[0].Status != "running" || runs[0].StartedNS < state.OnSinceNS {
		return state, cell, fmt.Errorf("%s: the calling run is not a running Resident run of this epoch: %w", method, ErrResidentOff)
	}
	return state, cell, nil
}

func (e *Engine) residentActionCall(ctx context.Context, caller, method string, args json.RawMessage) (json.RawMessage, error) {
	if method == "resident.restore_routing" {
		if err := strictHarnessJSON(args, &struct{}{}); err != nil {
			return nil, argumentError{err}
		}
		state, _, err := e.residentCell(ctx, caller, method)
		if err != nil {
			return nil, err
		}
		slack, err := e.RestoreResidentRouting(ctx, caller, state.Epoch)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]store.ResidentSlack{"slack": slack})
	}
	var a struct {
		Text      *string `json:"text"`
		Emoji     *string `json:"emoji"`
		To        *int64  `json:"to"`
		Artifacts []int64 `json:"artifacts"`
	}
	if err := strictHarnessJSON(args, &a); err != nil {
		return nil, argumentError{err}
	}
	action := store.ResidentAction{Kind: "message"}
	payload := a.Text
	if method == "resident.react" {
		action.Kind, payload = "reaction", a.Emoji
		if a.Text != nil || a.Artifacts != nil {
			return nil, argumentError{errors.New("resident.react takes emoji, not text or artifacts")}
		}
	} else if a.Emoji != nil {
		return nil, argumentError{errors.New("resident.reply takes text, not emoji")}
	}
	switch {
	case payload == nil || strings.TrimSpace(*payload) == "":
		return nil, argumentError{fmt.Errorf("%s requires non-empty %s", method, map[string]string{"message": "text", "reaction": "emoji"}[action.Kind])}
	case a.To != nil && *a.To <= 0:
		return nil, argumentError{fmt.Errorf("%s: to must be a positive message ID", method)}
	case a.Artifacts != nil && (len(a.Artifacts) == 0 || len(a.Artifacts) > maxReplyArtifacts):
		return nil, fmt.Errorf("%s: artifacts must list 1 to %d artifact ids", method, maxReplyArtifacts)
	}
	for i, id := range a.Artifacts {
		if id <= 0 || slices.Contains(a.Artifacts[:i], id) {
			return nil, fmt.Errorf("%s: artifacts must be distinct positive artifact ids from artifacts.publish", method)
		}
	}
	action.Artifacts = a.Artifacts
	action.Text = *payload
	if action.Kind == "reaction" {
		name, ok := emoji.Normalize(*payload)
		if !ok {
			return nil, fmt.Errorf("resident.react: unknown emoji %q; use an emoji name such as +1 or a standard emoji character", *payload)
		}
		action.Text = name
	}
	if a.To != nil {
		action.TargetMessageID = *a.To
	}
	state, cell, err := e.residentCell(ctx, caller, method)
	if err != nil {
		return nil, err
	}
	// Artifact ids extend the kind field, before the unrestricted text.
	identity := action.Kind
	for _, id := range action.Artifacts {
		identity += " " + strconv.FormatInt(id, 10)
	}
	identity += "\x00" + strconv.FormatInt(action.TargetMessageID, 10) + "\x00" + action.Text
	sum := sha256.Sum256([]byte(identity))
	action.ID = "resident/" + cell.runID + "/" + cell.toolCallID + "/" + hex.EncodeToString(sum[:8])
	action.RunID = cell.runID
	recorded, created, err := e.Store.RecordResidentAction(ctx, action)
	if err != nil {
		return nil, err
	}
	if created {
		e.observeResidentAction(recorded)
	}
	result := ResidentActionResult{ID: recorded.ID, Kind: recorded.Kind, Audience: recorded.Audience, To: recorded.TargetMessageID, Artifacts: recorded.Artifacts}
	switch {
	case !created:
		result.Status = "duplicate"
	case recorded.Audience == "local":
		result.Status = "recorded"
	case e.ResidentSend == nil:
		result.Status, result.Error = "not_queued", "Slack transport not configured"
	default:
		result.Status, err = e.ResidentSend(ctx, recorded, state.Epoch)
		if err != nil {
			result.Error = err.Error()
			if result.Status == "" {
				result.Status = "unknown"
			}
		}
	}
	return json.Marshal(result)
}

// residentActionRead is resident.action: the Resident reads one of its own
// explicit actions by ID in any mode.
func (e *Engine) residentActionRead(ctx context.Context, caller string, args json.RawMessage) (json.RawMessage, error) {
	var a struct {
		ID string `json:"id"`
	}
	if err := strictHarnessJSON(args, &a); err != nil {
		return nil, argumentError{err}
	}
	if a.ID == "" {
		return nil, argumentError{errors.New("resident.action requires id")}
	}
	if resident, err := e.Store.IsResident(ctx, caller); err != nil {
		return nil, err
	} else if !resident {
		return nil, errors.New("resident.action: only the Resident conversation can use it")
	}
	action, err := e.Store.ResidentActionByID(ctx, caller, a.ID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, fmt.Errorf("resident.action: no action %q in this conversation", a.ID)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"id": action.ID, "kind": action.Kind, "audience": action.Audience, "text": action.Text, "to": action.TargetMessageID,
		"artifacts": append([]int64{}, action.Artifacts...), "created_at": time.Unix(0, action.CreatedNS).UTC().Format(time.RFC3339Nano)})
}

// refuseResidentSlackReply keeps the Resident off slack.reply, whose
// audience is the conversation's first route rather than an input.
func (e *Engine) refuseResidentSlackReply(ctx context.Context, caller string) error {
	resident, err := e.Store.IsResident(ctx, caller)
	if err != nil {
		return err
	}
	if resident {
		return errors.New("slack.reply is not available to the Resident; use resident.reply, which answers a specific input")
	}
	return nil
}
