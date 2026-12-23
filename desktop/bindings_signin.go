package main

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// The host's subscription login. The host opens the browser and keeps the
// credential; the page sees only the stage, and for ChatGPT the code to enter.

func (a *App) SignIn() (Reply[localapi.SignIn], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.SignIn, error) { return c.SignIn(ctx) })
}

// StartSignIn begins a login; the page sets replace only after the owner agreed to replace the stored one.
func (a *App) StartSignIn(provider string, replace bool) (Reply[localapi.SignIn], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.SignIn, error) {
		return c.StartSignIn(ctx, provider, replace)
	})
}

func (a *App) CancelSignIn(id string) (Reply[localapi.SignIn], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.SignIn, error) {
		return c.CancelSignIn(ctx, id)
	})
}

// OpenSignIn opens the browser page of a waiting login again.
func (a *App) OpenSignIn(id string) (Reply[localapi.SignIn], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.SignIn, error) {
		return c.OpenSignIn(ctx, id)
	})
}

// SetDefaultModel changes the model an agent uses for new conversations.
func (a *App) SetDefaultModel(profile, requestID, provider, model string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.SetDefaultModel(ctx, requestID, provider, model, "")
	})
}
