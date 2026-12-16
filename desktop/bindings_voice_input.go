package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// SubmitVoice sends the owner's recognized speech as a follow_up input; prior
// is the earlier voice dialogue, which the model gets as context only. A
// Resident call passes its epoch, which admits the input only while the
// Resident is On at it; other calls pass 0.
func (a *App) SubmitVoice(profile, requestID, conversationID, text, prior string, epoch int64) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		payload, err := json.Marshal(localapi.InputPayload{Text: text, Mode: localapi.ModeFollowUp, Voice: &localapi.VoiceInput{Context: prior}, ResidentEpoch: epoch})
		if err != nil {
			return localapi.Receipt{}, err
		}
		return c.Command(ctx, localapi.Command{RequestID: requestID, Type: localapi.CommandInputSubmit, ConversationID: conversationID, Payload: payload})
	})
}
