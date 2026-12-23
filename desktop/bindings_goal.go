package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// SubmitGoal is Submit with text as the goal of the conversation. replaces is
// the unfinished goal the owner agreed to replace, epoch the Resident's; both
// may be zero.
func (a *App) SubmitGoal(profile, requestID, conversationID, text, mode string, attachmentIDs []string, epoch int64, replyTo, replaces string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		payload, err := json.Marshal(localapi.InputPayload{Text: text, Mode: mode, AttachmentIDs: attachmentIDs, ResidentEpoch: epoch, ReplyTo: replyTo, Goal: &localapi.InputGoal{Replaces: replaces}})
		if err != nil {
			return localapi.Receipt{}, err
		}
		return c.Command(ctx, localapi.Command{RequestID: requestID, Type: localapi.CommandInputSubmit, ConversationID: conversationID, Payload: payload})
	})
}

// GoalCommand is goal.pause, goal.resume, goal.clear or goal.close for one goal.
func (a *App) GoalCommand(profile, requestID, conversationID, kind, goalID string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.GoalCommand(ctx, requestID, kind, conversationID, goalID)
	})
}

// GoalEdit changes the text of a goal; revision is that of the text it was made from.
func (a *App) GoalEdit(profile, requestID, conversationID, goalID, revision, text string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.GoalEdit(ctx, requestID, conversationID, goalID, revision, text)
	})
}
