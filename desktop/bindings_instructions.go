package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// OwnerInstructions reads the profile's owner instructions and current revision.
func (a *App) OwnerInstructions(profile string) (Reply[localapi.OwnerInstructionsView], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.OwnerInstructionsView, error) {
		return c.OwnerInstructions(ctx)
	})
}

// SaveOwnerInstructions writes the profile's owner instructions at the expected revision.
func (a *App) SaveOwnerInstructions(profile string, request localapi.OwnerInstructionsRequest) (Reply[localapi.OwnerInstructionsView], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.OwnerInstructionsView, error) {
		return c.SaveOwnerInstructions(ctx, request)
	})
}
