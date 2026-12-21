package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

// Prewarmer refreshes the provider prompt cache for the prefix of a foreground
// request without generating output. binding is the PrewarmBinding of the
// foreground result that established the cache; the bridge must not send after deadline.
type Prewarmer interface {
	Prewarm(ctx context.Context, req Request, binding string, deadline time.Time) (Usage, error)
}

var prewarmBinding = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PrewarmSupportedModel reports whether provider/model is on the exact
// allowlist for Resident prompt-cache maintenance.
func PrewarmSupportedModel(p, model string) bool {
	return p == "anthropic" && (model == "claude-opus-5-5" || model == "claude-opus-5-6")
}

func prewarmable(req Request) bool {
	return PrewarmSupportedModel(req.Provider, req.Model) && req.CacheRetention == "long"
}

// Prewarm sends req once as the bridge method prewarm: no request dump, no retry
// and no completion. It fails unless the bridge reports complete usage with zero output.
func (b *Bridge) Prewarm(ctx context.Context, req Request, binding string, deadline time.Time) (Usage, error) {
	switch {
	case !prewarmable(req):
		return Usage{}, errors.New("prewarm supports only anthropic/claude-opus-5-5 and anthropic/claude-opus-5-6 with long cache retention")
	case req.Purpose != "" || req.ToolsDisabled || req.MaxOutputTokens != nil:
		return Usage{}, errors.New("prewarm takes a foreground request: no purpose, disabled tools or output limit")
	case req.Conversation == "":
		return Usage{}, errors.New("prewarm requires a conversation")
	case !prewarmBinding.MatchString(binding):
		return Usage{}, errors.New("prewarm requires the binding of the foreground request")
	case !time.Now().Before(deadline):
		return Usage{}, errors.New("prewarm deadline has passed")
	}
	req.DumpFile = ""
	raw, err := b.exchange(ctx, bridgeRequest{Method: "prewarm", Request: &req, PrewarmBinding: binding, PrewarmDeadlineMs: deadline.UnixMilli()})
	if err != nil {
		return Usage{}, err
	}
	var result struct {
		Usage *struct {
			Input       *int64 `json:"input"`
			Output      *int64 `json:"output"`
			TotalTokens *int64 `json:"totalTokens"`
			CacheRead   *int64 `json:"cacheRead"`
			CacheWrite  *int64 `json:"cacheWrite"`
		} `json:"usage"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&result) != nil || result.Usage == nil {
		return Usage{}, errors.New("provider bridge returned an invalid prewarm result")
	}
	u := result.Usage
	if u.Input == nil || u.Output == nil || u.TotalTokens == nil || u.CacheRead == nil || u.CacheWrite == nil ||
		*u.Input < 0 || *u.TotalTokens < 0 || *u.CacheRead < 0 || *u.CacheWrite < 0 {
		return Usage{}, errors.New("provider bridge returned invalid prewarm usage")
	}
	if *u.Output != 0 {
		return Usage{}, errors.New("provider generated output during prewarm")
	}
	// Subtracting non-negative counts cannot overflow, unlike summing them.
	if total := *u.TotalTokens; total == 0 || total < *u.Input || total-*u.Input < *u.CacheRead || total-*u.Input-*u.CacheRead != *u.CacheWrite {
		return Usage{}, errors.New("provider bridge returned inconsistent prewarm usage")
	}
	return Usage{Input: *u.Input, TotalTokens: *u.TotalTokens, CacheRead: *u.CacheRead, CacheWrite: *u.CacheWrite}, nil
}

// Prewarm sends the request with the same context window Complete would use.
func (r *Router) Prewarm(ctx context.Context, req Request, binding string, deadline time.Time) (Usage, error) {
	req.ContextWindow = r.ContextWindows[req.Provider+"/"+req.Model]
	return r.Bridge.Prewarm(ctx, req, binding, deadline)
}
