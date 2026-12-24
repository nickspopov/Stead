package apiserver

import (
	"bytes"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"net/http"
	"strings"
	"unicode/utf8"
)

const maxRequestIDBytes = 128

func validRequestID(id string) bool {
	if id == "" || len(id) > maxRequestIDBytes {
		return false
	}
	for _, r := range id {
		if r <= ' ' || r == 127 || r == '/' {
			return false
		}
	}
	return true
}

func (s *server) command(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var command localapi.Command
	if err := decodeStrict(r.Body, &command); err != nil {
		return err
	}
	if !validRequestID(command.RequestID) {
		return invalid("request_id must be 1..%d printable bytes without spaces or '/'", maxRequestIDBytes)
	}
	payload := bytes.NewReader(command.Payload)
	if len(command.Payload) == 0 {
		return invalid("payload is required")
	}
	if command.Type != localapi.CommandConversationCreate && command.Type != localapi.CommandResidentCreate && command.Type != localapi.CommandModelSetDefault && !jobCommand(command.Type) {
		if command.ConversationID == "" {
			return invalid("conversation_id is required")
		}
		if err := s.writable(ctx, command.ConversationID); err != nil {
			return err
		}
	}
	var receipt localapi.Receipt
	var err error
	switch command.Type {
	case localapi.CommandConversationCreate:
		if command.ConversationID != "" {
			return invalid("conversation.create takes no conversation_id")
		}
		var p localapi.CreateConversationPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if strings.TrimSpace(p.Name) == "" || len(p.Name) > 200 || !utf8.ValidString(p.Name) {
			return invalid("name must be 1..200 bytes of text")
		}
		receipt, err = s.create(ctx, command.RequestID, p)
	case localapi.CommandResidentCreate:
		if command.ConversationID != "" {
			return invalid("resident.create takes no conversation_id")
		}
		var p localapi.ResidentCreatePayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if strings.TrimSpace(p.Name) == "" || len(p.Name) > 200 || !utf8.ValidString(p.Name) {
			return invalid("name must be 1..200 bytes of text")
		}
		if p.Provider == "" || p.Model == "" {
			return invalid("provider and model are required")
		}
		if !p.ConfirmOn {
			return invalid("confirm_on must be true: the Resident starts On")
		}
		settings, settingsErr := residentStoreSettings(p.Settings)
		if settingsErr != nil {
			return settingsErr
		}
		receipt, err = s.createResident(ctx, command.RequestID, p, settings)
	case localapi.CommandInputSubmit:
		var p localapi.InputPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.Mode != localapi.ModeFollowUp && p.Mode != localapi.ModeSteer {
			return invalid("mode must be follow_up or steer")
		}
		if (strings.TrimSpace(p.Text) == "" && len(p.AttachmentIDs) == 0) || !utf8.ValidString(p.Text) {
			return invalid("text must be UTF-8 and non-empty without attachment_ids")
		}
		if len(p.Text) > limits.MaxInputBytes {
			return apiError(http.StatusRequestEntityTooLarge, localapi.CodeTooLarge, "input text exceeds max_input_bytes")
		}
		receipt, err = s.submit(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandChannelDeliver:
		var p localapi.ChannelPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if !localapi.ValidChannelName(p.Channel) || p.ID == "" || len(p.ID) > localapi.MaxChannelIDBytes || !utf8.ValidString(p.ID) {
			return invalid("channel must be 1..64 characters [A-Za-z0-9._-] and id 1..%d bytes of UTF-8", localapi.MaxChannelIDBytes)
		}
		if command.RequestID != localapi.ChannelRequestID(p.Channel, p.ID) {
			return invalid("request_id of channel.deliver must be ChannelRequestID(channel, id)")
		}
		if len(p.Text) > limits.MaxInputBytes {
			return apiError(http.StatusRequestEntityTooLarge, localapi.CodeTooLarge, "input text exceeds max_input_bytes")
		}
		receipt, err = s.deliver(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandConversationStop:
		var p localapi.StopPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.Scope != localapi.StopScopeConversation && p.Scope != localapi.StopScopeSubtree {
			return invalid(`stop requires scope "conversation" or "subtree"`)
		}
		origin, originErr := s.origin(ctx, command.ConversationID)
		if originErr != nil {
			return originErr
		}
		// Without expected_run_id a local stop is conversation-wide, as for Slack.
		if origin == localapi.OriginChild {
			return apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, "stopping a child conversation is not supported in this slice")
		}
		receipt, err = s.stop(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandModelSet:
		var p localapi.ModelSetPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.Model == "" {
			return invalid("model is required")
		}
		receipt, err = s.setModel(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandNativeToolsSet:
		var p localapi.NativeToolsPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.Tools == nil {
			return invalid("tools is required; an empty list turns all off")
		}
		receipt, err = s.setNativeTools(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandModelSetDefault:
		if command.ConversationID != "" {
			return invalid("model.set_default takes no conversation_id")
		}
		var p localapi.ModelSetPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.Model == "" {
			return invalid("model is required")
		}
		receipt, err = s.setModel(ctx, command.RequestID, "", p)
	case localapi.CommandContextCompact:
		var p localapi.CompactPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if len(p.Instructions) > localapi.MaxCompactInstructionsBytes || !utf8.ValidString(p.Instructions) {
			return invalid("instructions must be UTF-8 of at most %d bytes", localapi.MaxCompactInstructionsBytes)
		}
		receipt, err = s.compact(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandAgentCancel:
		var p localapi.AgentCancelPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if p.ChildID == "" {
			return invalid("child_id is required")
		}
		receipt, err = s.cancelAgent(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandQueueCancel:
		var p localapi.QueueCancelPayload
		if err = decodeStrict(payload, &p); err != nil {
			return err
		}
		if len(p.WorkIDs) == 0 || len(p.WorkIDs) > localapi.MaxQueueCancelIDs {
			return invalid("work_ids must list 1..%d ids", localapi.MaxQueueCancelIDs)
		}
		receipt, err = s.cancelQueued(ctx, command.RequestID, command.ConversationID, p)
	case localapi.CommandJobPause, localapi.CommandJobResume, localapi.CommandJobCancel:
		receipt, err = s.controlJob(ctx, command, payload)
	case localapi.CommandConversationRename:
		receipt, err = s.rename(ctx, command, payload)
	case localapi.CommandConversationBackground:
		receipt, err = s.setBackground(ctx, command, payload)
	case localapi.CommandConversationPin:
		receipt, err = s.pin(ctx, command, payload)
	case localapi.CommandReminderDone, localapi.CommandReminderSnooze:
		receipt, err = s.answerReminder(ctx, command, payload)
	case localapi.CommandGoalEdit, localapi.CommandGoalPause, localapi.CommandGoalResume, localapi.CommandGoalClear, localapi.CommandGoalClose:
		receipt, err = s.goalCommand(ctx, command, payload)
	case localapi.CommandReminderKickOff:
		receipt, err = s.kickOffReminder(ctx, command, payload)
	default:
		return invalid("unknown command type %q", command.Type)
	}
	if err != nil {
		return err
	}
	status := http.StatusOK
	if receipt.Status == localapi.ReceiptAccepted || receipt.Status == host.ReceiptPending {
		status = http.StatusAccepted
	}
	return writeJSON(w, status, receipt)
}

func (s *server) receipt(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("request")
	if !validRequestID(id) {
		return invalid("invalid request_id")
	}
	receipt, err := s.lookupReceipt(r.Context(), id)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, receipt)
}
