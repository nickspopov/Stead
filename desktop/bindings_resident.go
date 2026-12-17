package main

import (
	"context"
	"encoding/json"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Resident reads the profile's Resident; the data is null when it has none.
func (a *App) Resident(profile string) (Reply[*localapi.Resident], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (*localapi.Resident, error) {
		resident, ok, err := c.Resident(ctx)
		if !ok {
			return nil, err
		}
		return &resident, nil
	})
}

func (a *App) ResidentCreate(profile, requestID string, payload localapi.ResidentCreatePayload) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.ResidentCreate(ctx, requestID, payload)
	})
}

func (a *App) ResidentMode(profile string, request localapi.ResidentModeRequest) (Reply[localapi.Resident], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Resident, error) {
		return c.ResidentMode(ctx, request)
	})
}

func (a *App) ResidentSettings(profile string) (Reply[localapi.ResidentSettingsView], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ResidentSettingsView, error) {
		return c.ResidentSettings(ctx)
	})
}

// ResidentDefaults reads the settings a new Resident on provider/model would
// start with; the daemon refuses it while a Resident exists.
func (a *App) ResidentDefaults(profile, provider, model string) (Reply[localapi.ResidentSettingsView], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ResidentSettingsView, error) {
		return c.ResidentDefaults(ctx, provider, model)
	})
}

func (a *App) ResidentSave(profile string, request localapi.ResidentSettingsRequest) (Reply[localapi.ResidentSettingsView], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ResidentSettingsView, error) {
		return c.ResidentSave(ctx, request)
	})
}

func (a *App) ResidentHeartbeat(profile string, request localapi.ResidentHeartbeatRequest) (Reply[localapi.ResidentHeartbeatReply], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ResidentHeartbeatReply, error) {
		return c.ResidentHeartbeat(ctx, request)
	})
}

func (a *App) ResidentInspection(profile string, runsBefore, foldsBefore int64) (Reply[localapi.ResidentInspection], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ResidentInspection, error) {
		return c.ResidentInspection(ctx, runsBefore, foldsBefore)
	})
}

// SubmitResident is Submit with attachments, admitted only while the Resident
// is On at epoch. replyTo is the Chat key of the agent message the input
// replies to, "" for none.
func (a *App) SubmitResident(profile, requestID, conversationID, text, mode string, attachmentIDs []string, epoch int64, replyTo string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		payload, err := json.Marshal(localapi.InputPayload{Text: text, Mode: mode, AttachmentIDs: attachmentIDs, ResidentEpoch: epoch, ReplyTo: replyTo})
		if err != nil {
			return localapi.Receipt{}, err
		}
		return c.Command(ctx, localapi.Command{RequestID: requestID, Type: localapi.CommandInputSubmit, ConversationID: conversationID, Payload: payload})
	})
}
