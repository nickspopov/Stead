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

func init() {
	registerCapabilities(
		Capability{"resident.settings", "The Resident only, while On: read or change your own Resident settings. Without arguments returns mode, epoch, revision, the effective settings, units (budgetTokens, tailTokens, segmentTokens and foldTargetTokens estimated tokens, the tail at about 3 UTF-8 bytes of text per token plus message framing and media, a segment text only; foldTokens UTF-8 bytes), when a change applies, the exact Instructions block the next run would show and the exact instructions of your next voice call (voiceCallInstructions). A change names the revision it was based on; a stale or concurrently changed revision, or Off, changes nothing. A change starts no run: slack flags apply to the next inbound Slack event, voiceInstructions from the next voice call, everything else (autoReply included) from the next run; the run in progress keeps its admitted snapshot. preview validates and renders without saving. Agreement, mode, model and prewarmDailyLimit (the owner's daily grant of cache maintenance requests, shown in settings) are not settings here.", map[string]string{"autoReply": "optional true: a run's final text answers its input; false: only explicit actions publish", "slack": "optional object of booleans dm, mentions: route the owner's Slack direct messages or @mentions here; omitted flags keep their value", "prompt": "optional Resident prompt text, at most 65536 UTF-8 bytes; empty string clears it", "budgetTokens": "optional positive estimated tokens of visible context before folding", "tailTokens": "optional estimated tokens kept verbatim, below budgetTokens", "segmentTokens": "optional estimated tokens per folded segment, below budgetTokens", "foldTokens": "optional UTF-8 bytes per fold, below segmentTokens; changes only while foldTargetTokens is 0", "foldTargetTokens": "optional estimated tokens a fold aims at, below segmentTokens and at most 16000; 0 caps folds at foldTokens bytes instead; not together with foldTokens", "mergeFanIn": "optional 2..16 folds merged into one of the next level; 0 means 4", "instructions": "optional object of booleans communication, folding, recall, memory, heartbeat, selfManagement; omitted flags keep their value", "prewarmMinutes": "optional idle minutes before a cache maintenance request: 0 pauses, 40..50 needs a positive prewarmDailyLimit from the owner", "voiceInstructions": "optional text appended to the instructions of your voice calls, at most 8192 UTF-8 bytes; empty string clears it", "revision": "revision from the latest read; required to save", "preview": "optional true: validate and render the result without saving"}},
		Capability{"resident.reply", "The Resident only, while On, from a running turn: publish a message that answers one input. Without to it answers this turn's direct input (its Slack thread, or the local chat); a turn with no direct input replies in the local chat. Final text is published only as the delivery mode says, so do not repeat this reply there. To show the owner a video or image in Chat, publish it with artifacts.publish and pass its id in resident.reply(artifacts=[id]); a publication alone stays in Activity. Artifacts play only in the local Chat: a reply to a Slack input with artifacts is refused. Returns {id, kind, audience, to, status, error, artifacts}: status recorded (local chat), queued, rejected, not_queued or unknown (Slack), or duplicate for the same call repeated in one cell, which sends nothing again. Queued is not delivered.", map[string]string{"text": "Markdown text, non-empty", "to": "optional positive message ID of an earlier direct input of this conversation to answer instead", "artifacts": "optional list of 1 to 4 distinct ids returned by artifacts.publish in this conversation: live videos or images shown in order in the local Chat message"}},
		Capability{"resident.react", "The Resident only, while On, from a running turn: add an emoji reaction to one input. Without to it reacts to this turn's direct input; a turn without one is refused. Returns the same shape and statuses as resident.reply.", map[string]string{"emoji": "a standard emoji character or an emoji name such as +1 (custom names too), colons optional", "to": "optional positive message ID of an earlier direct input of this conversation"}},
		Capability{"resident.action", "The Resident only, in any mode: read one of your own explicit resident.reply or resident.react actions in this conversation by its action ID (the id resident.reply returned, also named in [host reply-to] notes). An action ID is not a message ID. Returns {id, kind, audience, text, to, artifacts, created_at} with the full text.", map[string]string{"id": "action ID string, such as resident/<run>/<call>/<hash>"}},
		Capability{"resident.restore_routing", "The Resident only, while On, from a running turn: apply the Slack routing backup saved when you last turned off (DM and mention routing flags only). Refused when there is no backup or routing was set since. Use it only when the owner asks. Returns {slack: {dm, mentions}}.", map[string]string{}},
		Capability{"resident.turn_off", "The Resident only, while On, from a running turn: turn yourself Off. Intake closes at once and Slack routing is cleared after its backup is saved; this call returns {id, mode: stopping, epoch, finishing} without waiting. Your turn ends after this cell with no further step, nothing more is sent from it, and the host then drains to Off. Only the owner turns you On again.", map[string]string{}},
	)
}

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
