package provider

import (
	"context"
	"os"
	"strings"
)

// Router sends claude-cli requests to the claude CLI, agy requests to the agy
// CLI and every other provider to the Node bridge.
type Router struct {
	Bridge *Bridge
	Claude *ClaudeCLI
	Agy    *Agy
	// ContextWindows maps "provider/model" to a token window that replaces the
	// bridge catalog value; for agy it bounds only a replayed transcript, and
	// claude-cli ignores it.
	ContextWindows map[string]int
}

func (r *Router) Complete(ctx context.Context, req Request) (Result, error) {
	if req.Provider == ClaudeCLIProvider || req.Provider == AgyProvider {
		// CLI providers build their own request, which is not captured; drop the conversation's
		// older bridge dump so it cannot pass for this one.
		if path := RequestDumpPath(r.Bridge.DumpDir, req.Conversation); r.Bridge.DumpDir != "" && path != "" && req.Purpose == "" {
			_ = os.Remove(path)
		}
		if req.Provider == AgyProvider {
			req.ContextWindow = r.ContextWindows[req.Provider+"/"+req.Model]
			return r.Agy.Complete(ctx, req)
		}
		return r.Claude.Complete(ctx, req)
	}
	req.ContextWindow = r.ContextWindows[req.Provider+"/"+req.Model]
	return r.Bridge.Complete(ctx, req)
}

func (r *Router) Models(ctx context.Context) ([]Model, error) {
	models, err := r.Bridge.Models(ctx)
	if err != nil {
		return nil, err
	}
	for i, model := range models {
		if window := r.ContextWindows[model.Provider+"/"+model.ID]; window > 0 {
			models[i].ContextWindow = window
		}
	}
	return append(append(models, r.Claude.Models()...), r.Agy.Models()...), nil
}

func (r *Router) ResolveModel(ctx context.Context, selector string) (string, string, error) {
	if strings.HasPrefix(selector, AgyProvider+"/") {
		if _, err := r.Agy.load(ctx); err != nil {
			return "", "", err
		}
	}
	models, err := r.Models(ctx)
	if err != nil {
		return "", "", err
	}
	return resolveModel(models, selector)
}

// PrepareModel loads the agy catalog for an agy model, so its window and image
// support are known before the first request; other providers need nothing.
func (r *Router) PrepareModel(ctx context.Context, provider, _ string) error {
	if provider != AgyProvider {
		return nil
	}
	_, err := r.Agy.load(ctx)
	return err
}

func (r *Router) ValidateModel(ctx context.Context, provider, model, thinking string) error {
	switch provider {
	case ClaudeCLIProvider:
		return r.Claude.ValidateModel(ctx, provider, model, thinking)
	case AgyProvider:
		return r.Agy.ValidateModel(ctx, provider, model, thinking)
	}
	return r.Bridge.ValidateModel(ctx, provider, model, thinking)
}

func (r *Router) ValidateAuthorization(ctx context.Context, provider, model, thinking string) error {
	switch provider {
	case ClaudeCLIProvider:
		return r.Claude.ValidateAuthorization(ctx, provider, model, thinking)
	case AgyProvider:
		return r.Agy.ValidateAuthorization(ctx, provider, model, thinking)
	}
	return r.Bridge.ValidateAuthorization(ctx, provider, model, thinking)
}
