package main

import (
	"context"
	"fmt"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Profile lifecycle on a host root (HTTP API /v1/profiles). Daemon-wide calls: the
// profile id is an argument; the host validates ids, names and states.

// CreateProfile creates an agent; copyHuman copies human.md from the default agent.
func (a *App) CreateProfile(id, name, role, model string, copyHuman bool) (Reply[localapi.Profile], error) {
	files := []string{}
	if copyHuman {
		files = []string{"human.md"}
	}
	profile := localclient.NewProfile{ID: id, Name: name, Role: role, Model: model, Copy: files}
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.Profile, error) {
		return c.CreateProfile(ctx, profile)
	})
}

func (a *App) RenameProfile(id, name string) (Reply[localapi.Profile], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.Profile, error) {
		return c.RenameProfile(ctx, id, name)
	})
}

// ProfileLifecycle starts, stops or restarts profile id.
func (a *App) ProfileLifecycle(id, action string) (Reply[localapi.Profile], error) {
	if action != "start" && action != "stop" && action != "restart" {
		return Reply[localapi.Profile]{}, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: fmt.Sprintf("unknown lifecycle action %q", action)})
	}
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.Profile, error) {
		return c.ProfileLifecycle(ctx, id, action)
	})
}

func (a *App) ArchiveProfile(id string) (Reply[localclient.ProfileArchive], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localclient.ProfileArchive, error) {
		return c.ArchiveProfile(ctx, id)
	})
}
