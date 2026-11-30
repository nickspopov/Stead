package provider

import (
	"context"
	"os"
)

// Router sends claude-cli requests to the claude CLI and every other provider
// to the Node bridge.
type Router struct {
	Bridge *Bridge
	Claude *ClaudeCLI
	// ContextWindows maps "provider/model" to a token window that replaces the
	// bridge catalog value; claude-cli has no window control and ignores it.
	ContextWindows map[string]int
}

func (r *Router) Complete(ctx context.Context, req Request) (Result, error) {
	if req.Provider == ClaudeCLIProvider {
		// claude-cli builds its own request, which is not captured; drop the conversation's
		// older bridge dump so it cannot pass for this one.
		if path := RequestDumpPath(r.Bridge.DumpDir, req.Conversation); r.Bridge.DumpDir != "" && path != "" && req.Purpose == "" {
			_ = os.Remove(path)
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
	return append(models, r.Claude.Models()...), nil
}

func (r *Router) ResolveModel(ctx context.Context, selector string) (string, string, error) {
	models, err := r.Models(ctx)
	if err != nil {
		return "", "", err
	}
	return resolveModel(models, selector)
}

func (r *Router) ValidateModel(ctx context.Context, provider, model, thinking string) error {
	if provider == ClaudeCLIProvider {
		return r.Claude.ValidateModel(ctx, provider, model, thinking)
	}
	return r.Bridge.ValidateModel(ctx, provider, model, thinking)
}

func (r *Router) ValidateAuthorization(ctx context.Context, provider, model, thinking string) error {
	if provider == ClaudeCLIProvider {
		return r.Claude.ValidateAuthorization(ctx, provider, model, thinking)
	}
	return r.Bridge.ValidateAuthorization(ctx, provider, model, thinking)
}
