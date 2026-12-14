package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// SubmitVoice sends the owner's recognized speech as a follow_up input; prior
// is the earlier voice dialogue, which the model gets as context only.
func (a *App) SubmitVoice(profile, requestID, conversationID, text, prior string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		payload, err := json.Marshal(localapi.InputPayload{Text: text, Mode: localapi.ModeFollowUp, Voice: &localapi.VoiceInput{Context: prior}})
		if err != nil {
			return localapi.Receipt{}, err
		}
		return c.Command(ctx, localapi.Command{RequestID: requestID, Type: localapi.CommandInputSubmit, ConversationID: conversationID, Payload: payload})
	})
}
