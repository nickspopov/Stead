package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Message struct {
	Role         string          `json:"role"`
	Text         string          `json:"text,omitempty"`
	ToolCallID   string          `json:"toolCallId,omitempty"`
	ToolName     string          `json:"toolName,omitempty"`
	Arguments    string          `json:"arguments,omitempty"`
	ProviderData json.RawMessage `json:"providerData,omitempty"`
	Images       json.RawMessage `json:"images,omitempty"`
	Audio        json.RawMessage `json:"audio,omitempty"`
	// Owner marks a user row that the owner wrote, by its stored source.
	Owner bool `json:"-"`
}
type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// Usage contains reported Pi terminal token counts, not context estimates.
// A nil Result.Usage means the provider did not report complete usage.
type Usage struct {
	Input       int64 `json:"input"`
	Output      int64 `json:"output"`
	TotalTokens int64 `json:"totalTokens"`
	// Prompt-cache counts; zero means none or not reported. Input excludes them.
	CacheRead  int64 `json:"cacheRead,omitempty"`
	CacheWrite int64 `json:"cacheWrite,omitempty"`
}

type Result struct {
	Text         string          `json:"text"`
	ToolCalls    []ToolCall      `json:"toolCalls"`
	ProviderData json.RawMessage `json:"providerData,omitempty"`
	Usage        *Usage          `json:"usage,omitempty"`
	// NativeRows are history rows for the response's native tool calls (see
	// NativeTools). They go into the history with the response: after its text,
	// or before the row of a response that also calls python_repl. With them
	// the response is not the final answer.
	NativeRows []Message `json:"-"`
	// ServedModel is the model that answered when it differs from the requested one.
	ServedModel string `json:"servedModel,omitempty"`
	// PrewarmBinding identifies the route that established this result's cache, for Prewarm.
	PrewarmBinding string `json:"-"`
}
type Request struct {
	Provider        string    `json:"provider"`
	Model           string    `json:"model"`
	System          string    `json:"system"`
	Messages        []Message `json:"messages"`
	ToolsDisabled   bool      `json:"toolsDisabled,omitempty"`
	Thinking        string    `json:"thinking,omitempty"`
	MaxOutputTokens *int      `json:"maxOutputTokens,omitempty"`
	Purpose         string    `json:"purpose,omitempty"`
	// CacheRetention is pi-ai's none, short or long; empty leaves pi-ai's default.
	CacheRetention string `json:"cacheRetention,omitempty"`
	// Conversation keys claude-cli's parked process and the Pi session (Codex prompt cache key).
	Conversation string `json:"conversation,omitempty"`
	// ContextWindow is the window of the run (ContextSizes.Window) that pi-ai clamps output against and
	// that bounds an agy transcript; zero keeps the catalog value.
	ContextWindow int `json:"contextWindow,omitempty"`
	// DumpFile is where the bridge writes the final provider request body; set by Bridge.Complete.
	DumpFile string `json:"dumpFile,omitempty"`
	// Native are the tools claude-cli may run itself; other providers have none.
	Native *NativeTools `json:"-"`
}

type modelWaitKey struct{}

// WithModelWait attaches a live observer to a run, not to its replayable requests.
// A delayed attempt reports true, then false at first output or before returning.
func WithModelWait(ctx context.Context, observe func(bool)) context.Context {
	return context.WithValue(ctx, modelWaitKey{}, observe)
}

// ReportModelWait notifies the foreground run, if present, on the caller's goroutine.
func ReportModelWait(ctx context.Context, delayed bool) {
	if observe, ok := ctx.Value(modelWaitKey{}).(func(bool)); ok {
		observe(delayed)
	}
}

// Model describes a model in the pinned provider catalog, without credentials.
type Model struct {
	Provider      string   `json:"provider"`
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ContextWindow int      `json:"contextWindow"`
	Input         []string `json:"input"`
	Reasoning     bool     `json:"reasoning"`
	// ThinkingLevels, when set, are the model's accepted thinking values, lowest first.
	ThinkingLevels []string `json:"thinkingLevels,omitempty"`
	// OwnsContext marks a model whose provider keeps and compacts the
	// authoritative conversation itself (agy); Stead never compacts it.
	OwnsContext bool `json:"ownsContext,omitempty"`
	// PriceTiers are the higher prices of large requests, if the model has any.
	PriceTiers []PriceTier `json:"priceTiers,omitempty"`
}
type Client interface {
	Complete(context.Context, Request) (Result, error)
}

// Bridge starts a separately owned provider process per request. No model loop or
// conversation state lives there; cancellation reaps it before returning.
type Bridge struct {
	Node     string
	Script   string
	AuthFile string
	Env      []string
	// DumpDir, when set, receives the last conversation request per conversation (RequestDumpPath).
	DumpDir string
}

var dumpName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// RequestDumpPath is the file holding the last provider request of a conversation,
// or "" when the conversation ID is not a safe file name.
func RequestDumpPath(dir, conversation string) string {
	if !dumpName.MatchString(conversation) {
		return ""
	}
	return filepath.Join(dir, conversation+".json")
}

type bridgeRequest struct {
	ID     string `json:"id"`
	Method string `json:"method"`
	*Request
	Video             json.RawMessage `json:"video,omitempty"`
	PrewarmBinding    string          `json:"prewarmBinding,omitempty"`
	PrewarmDeadlineMs int64           `json:"prewarmDeadlineMs,omitempty"`
}

func (r *Router) VideoView(ctx context.Context, video json.RawMessage) (json.RawMessage, error) {
	// An upload is not a completion: never retry or write a request dump.
	return r.Bridge.exchange(ctx, bridgeRequest{Method: "videoView", Video: video})
}

func (b *Bridge) request(ctx context.Context, method string, req *Request) (json.RawMessage, error) {
	return b.exchange(ctx, bridgeRequest{Method: method, Request: req})
}

// A completion attempt with no model output for modelWaitWarn is reported late; one with none for
// modelWaitTimeout fails with ErrFirstOutputTimeout, without retry. Tests shorten them.
var modelWaitWarn, modelWaitTimeout = 60 * time.Second, 5 * time.Minute

var ErrFirstOutputTimeout = errors.New("provider failed (first_output_timeout): no model output before the first-output deadline")

// MaxRequestFrameBytes is the bridge's bound on one inbound JSON frame, newline excluded.
const MaxRequestFrameBytes = 64 << 20

// ErrRequestTooLarge wraps a request whose frame exceeds MaxRequestFrameBytes; it is never sent.
var ErrRequestTooLarge = errors.New("provider failed (request_too_large)")

func (b *Bridge) exchange(ctx context.Context, frame bridgeRequest) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	frame.ID = "request-1"
	encoded := new(bytes.Buffer)
	if err := json.NewEncoder(encoded).Encode(frame); err != nil {
		return nil, fmt.Errorf("encode provider request: %w", err)
	}
	if size := encoded.Len() - 1; size > MaxRequestFrameBytes {
		return nil, fmt.Errorf("%w: request frame is %d bytes, limit %d bytes", ErrRequestTooLarge, size, MaxRequestFrameBytes)
	}
	args := []string{b.Script}
	if b.AuthFile != "" {
		args = append(args, "--auth-file", b.AuthFile)
	}
	cmd := exec.CommandContext(ctx, b.Node, args...)
	cmd.Env = b.Env
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	// Provider diagnostics are deliberately not copied into model context or logs.
	cmd.Stderr = io.Discard
	if err = cmd.Start(); err != nil {
		return nil, fmt.Errorf("start provider bridge: %w", err)
	}
	var warn, stall <-chan time.Time
	late := false
	if frame.Method == "complete" {
		warnTimer, stallTimer := time.NewTimer(modelWaitWarn), time.NewTimer(modelWaitTimeout)
		defer warnTimer.Stop()
		defer stallTimer.Stop()
		warn, stall = warnTimer.C, stallTimer.C
	}
	defer func() {
		if late {
			ReportModelWait(ctx, false)
		}
	}()
	lines := make(chan []byte)
	readDone := make(chan struct{})
	var readErr error
	done := make(chan struct{})
	defer func() {
		close(done)
		_ = cmd.Process.Kill()
		_ = stdin.Close()
		_ = stdout.Close()
		<-readDone
		_ = cmd.Wait()
	}()
	go func() {
		defer close(readDone)
		_, err := encoded.WriteTo(stdin)
		// The frame can be 64 MiB; do not hold it while the response streams.
		encoded = nil
		if err != nil {
			readErr = fmt.Errorf("write provider request: %w", err)
			return
		}
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 4096), 16<<20)
		for scanner.Scan() {
			select {
			case lines <- bytes.Clone(scanner.Bytes()):
			case <-done:
				return
			}
		}
		if err := scanner.Err(); err != nil {
			readErr = fmt.Errorf("provider response framing: %w", err)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-warn:
			warn, late = nil, true
			ReportModelWait(ctx, true)
		case <-stall:
			return nil, ErrFirstOutputTimeout
		case <-readDone:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if readErr != nil {
				return nil, readErr
			}
			return nil, errors.New("provider bridge closed without terminal result")
		case line := <-lines:
			var response struct {
				ID       string          `json:"id"`
				OK       bool            `json:"ok"`
				Progress bool            `json:"progress"`
				Result   json.RawMessage `json:"result"`
				Error    struct {
					Code     string `json:"code"`
					Message  string `json:"message"`
					Upstream string `json:"upstream"`
				} `json:"error"`
			}
			if err = json.Unmarshal(line, &response); err != nil {
				return nil, errors.New("provider bridge returned malformed JSON")
			}
			if response.ID != "request-1" {
				return nil, errors.New("provider response correlation mismatch")
			}
			if response.Progress {
				if stall == nil || response.OK || response.Result != nil || response.Error.Code != "" {
					return nil, errors.New("unexpected provider progress frame")
				}
				warn, stall = nil, nil
				if late {
					late = false
					ReportModelWait(ctx, false)
				}
				continue
			}
			if !response.OK {
				return nil, &bridgeFailure{response.Error.Code, response.Error.Message, response.Error.Upstream}
			}
			return response.Result, nil
		}
	}
}

func (b *Bridge) Models(ctx context.Context) ([]Model, error) {
	raw, err := b.request(ctx, "models", nil)
	if err != nil {
		return nil, err
	}
	var models []Model
	if json.Unmarshal(raw, &models) != nil || models == nil {
		return nil, errors.New("provider bridge returned invalid model catalog")
	}
	seen := map[string]bool{}
	for _, model := range models {
		key := model.Provider + "/" + model.ID
		if model.Provider == "" || model.ID == "" || model.Name == "" || model.ContextWindow <= 0 || len(model.Input) == 0 || seen[key] {
			return nil, errors.New("provider bridge returned invalid model catalog")
		}
		seen[key] = true
	}
	return models, nil
}

// ValidateAuthorization checks model support and configured credential readiness.
// It may refresh an expired OAuth credential, but never sends a model request.
func (b *Bridge) ValidateAuthorization(ctx context.Context, provider, model, thinking string) error {
	return b.validate(ctx, "validateAuthorization", provider, model, thinking)
}

// ValidateModel checks model and thinking support without credentials or a completion.
func (b *Bridge) ValidateModel(ctx context.Context, provider, model, thinking string) error {
	return b.validate(ctx, "validateModel", provider, model, thinking)
}

func (b *Bridge) validate(ctx context.Context, method, provider, model, thinking string) error {
	raw, err := b.request(ctx, method, &Request{Provider: provider, Model: model, Thinking: thinking})
	if err != nil {
		return err
	}
	var result map[string]json.RawMessage
	if json.Unmarshal(raw, &result) != nil || result == nil || len(result) != 0 {
		return errors.New("provider bridge returned invalid model validation result")
	}
	return nil
}

// ResolveModel accepts an exact provider/model selector or an unambiguous model ID.
func (b *Bridge) ResolveModel(ctx context.Context, selector string) (string, string, error) {
	models, err := b.Models(ctx)
	if err != nil {
		return "", "", err
	}
	return resolveModel(models, selector)
}

func resolveModel(models []Model, selector string) (string, string, error) {
	for _, model := range models {
		if selector == model.Provider+"/"+model.ID {
			return model.Provider, model.ID, nil
		}
	}
	var match *Model
	for i := range models {
		if selector == models[i].ID {
			if match != nil {
				return "", "", errors.New("ambiguous model ID; use provider/model")
			}
			match = &models[i]
		}
	}
	if match == nil {
		return "", "", errors.New("model is not in the pinned provider catalog")
	}
	return match.Provider, match.ID, nil
}

// bridgeFailure is the bridge's sanitized error. upstream is set only for a
// rejected request (HTTP 400 invalid_request_error): the provider's bounded
// reason, kept out of message so classification never reads upstream text.
type bridgeFailure struct{ code, message, upstream string }

func (f *bridgeFailure) Error() string {
	if f.upstream != "" {
		return fmt.Sprintf("provider failed (%s): %s: %s", f.code, f.message, f.upstream)
	}
	return fmt.Sprintf("provider failed (%s): %s", f.code, f.message)
}

// transientFailure matches the status and class the bridge reports for rate
// limits, overload, server errors and dropped connections.
var transientFailure = regexp.MustCompile(`\(.*(HTTP 429|HTTP 5\d\d|rate_limit_error|overloaded_error|api_error|timeout_error|Connection error|Request timed out|timed out|fetch failed|socket hang up|ECONNRESET|ECONNREFUSED|ETIMEDOUT|EAI_AGAIN|ENOTFOUND|terminated)`)

func (f *bridgeFailure) transient() bool {
	return f.code == "provider_failed" && transientFailure.MatchString(f.message)
}

var (
	failureCode   = regexp.MustCompile(`provider failed \(([a-z_]+)\)`)
	failureDetail = regexp.MustCompile(`\(([^()]*)\)$`)
)

// FailureClass names a provider error without upstream text, safe to persist:
// the failure code and, from the bridge, its status and class names. It is
// empty for errors that are not provider failures.
func FailureClass(err error) string {
	var failure *bridgeFailure
	if errors.As(err, &failure) {
		if detail := failureDetail.FindStringSubmatch(failure.message); detail != nil {
			return failure.code + ": " + detail[1]
		}
		return failure.code
	}
	if err == nil {
		return ""
	}
	if code := failureCode.FindStringSubmatch(err.Error()); code != nil {
		return code[1]
	}
	return ""
}

var (
	errSignIn = errors.New("provider sign-in")
	errLimit  = errors.New("provider limit")
)

// SignInFailure reports that the provider has no usable credential for the
// request: none is stored, its refresh failed or the provider refused it.
// Like LimitFailure it also recognizes a failure joined with an earlier one.
func SignInFailure(err error) bool {
	if errors.Is(err, errSignIn) {
		return true
	}
	class := FailureClass(err)
	return class == "claude_cli_logged_out" || class == "agy_logged_out"
}

// LimitFailure reports that the provider refused the request for its rate or
// the account's usage limit.
func LimitFailure(err error) bool { return errors.Is(err, errLimit) }

// The bridge's own status and class names of a failed request. Codex reports
// its usage limit without a status.
var (
	failureStatus = regexp.MustCompile(`\([^()]*\bHTTP (\d{3})\b[^()]*\)$`)
	usageLimit    = regexp.MustCompile(`\([^()]*\b(usage limit|usage_limit_reached)\b[^()]*\)$`)
)

func (f *bridgeFailure) signIn() bool {
	return f.code == "auth_required" || f.code == "auth_refresh" || f.code == "provider_failed" && f.status() == "401"
}

func (f *bridgeFailure) limited() bool {
	status := f.status()
	return f.code == "provider_failed" && (status == "429" || status == "" && usageLimit.MatchString(f.message))
}

func (f *bridgeFailure) status() string {
	if match := failureStatus.FindStringSubmatch(f.message); match != nil {
		return match[1]
	}
	return ""
}

// SignInMessage is the owner-facing sentence of a missing sign-in, without the
// error's code, or "". It is the bridge's own text, never upstream text.
func SignInMessage(err error) string {
	var failure *bridgeFailure
	if errors.As(err, &failure) && (failure.code == "auth_required" || failure.code == "auth_refresh") {
		return failure.message
	}
	return ""
}

var errRefusal = errors.New("provider refusal")

func (f *bridgeFailure) Is(target error) bool {
	switch target {
	case errRefusal:
		return f.code == "provider_refusal"
	case errSignIn:
		return f.signIn()
	case errLimit:
		return f.limited()
	}
	return false
}

// IsRefusal also recognizes a refusal joined with an earlier overflow error.
func IsRefusal(err error) bool { return errors.Is(err, errRefusal) }

// ContextOverflow reports a request longer than the model's window or the bridge frame.
func ContextOverflow(err error) bool {
	if errors.Is(err, ErrRequestTooLarge) {
		return true
	}
	var failure *bridgeFailure
	if errors.As(err, &failure) {
		return strings.Contains(failure.message, "context_overflow")
	}
	return err != nil && strings.Contains(err.Error(), "context_overflow")
}

// About eight minutes in all: provider and network outages of several minutes were seen.
var transientRetryDelays = []time.Duration{2 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second, 120 * time.Second, 240 * time.Second}

// retryTransient repeats attempt after each of transientRetryDelays while it
// fails. Only explicit transient failures are retryable. A first-output timeout
// is not evidence that the upstream request was rejected.
func retryTransient(ctx context.Context, attempt func() error) error {
	err := attempt()
	for _, delay := range transientRetryDelays {
		var failure *bridgeFailure
		if !errors.As(err, &failure) || !failure.transient() {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		err = attempt()
	}
	return err
}

func (b *Bridge) Complete(ctx context.Context, req Request) (Result, error) {
	if req.Purpose != "" && (req.Purpose != "summary" || !req.ToolsDisabled) {
		return Result{}, errors.New("purpose must be summary with tools disabled, or omitted")
	}
	if req.MaxOutputTokens != nil && (*req.MaxOutputTokens <= 0 || int64(*req.MaxOutputTokens) > 1<<53-1) {
		return Result{}, errors.New("maxOutputTokens must be a positive safe integer")
	}
	req.DumpFile = ""
	if b.DumpDir != "" && req.Purpose == "" {
		req.DumpFile = RequestDumpPath(b.DumpDir, req.Conversation)
	}
	var raw json.RawMessage
	err := retryTransient(ctx, func() (err error) {
		raw, err = b.request(ctx, "complete", &req)
		return err
	})
	if err != nil {
		return Result{}, err
	}
	var terminal struct {
		Text           *string         `json:"text"`
		ToolCalls      *[]ToolCall     `json:"toolCalls"`
		ProviderData   json.RawMessage `json:"providerData,omitempty"`
		Usage          json.RawMessage `json:"usage,omitempty"`
		ServedModel    string          `json:"servedModel,omitempty"`
		PrewarmBinding json.RawMessage `json:"prewarmBinding"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &terminal) != nil || terminal.Text == nil || terminal.ToolCalls == nil {
		return Result{}, errors.New("provider bridge omitted terminal result fields")
	}
	result := Result{Text: *terminal.Text, ToolCalls: *terminal.ToolCalls, ProviderData: terminal.ProviderData, ServedModel: terminal.ServedModel}
	// Optional maintenance metadata must never invalidate a completed turn.
	var binding string
	if prewarmable(req) && len(terminal.PrewarmBinding) > 0 && json.Unmarshal(terminal.PrewarmBinding, &binding) == nil && prewarmBinding.MatchString(binding) {
		result.PrewarmBinding = binding
	}
	if len(terminal.Usage) != 0 && string(terminal.Usage) != "null" {
		var usage struct {
			Input       *int64 `json:"input"`
			Output      *int64 `json:"output"`
			TotalTokens *int64 `json:"totalTokens"`
			CacheRead   int64  `json:"cacheRead"`
			CacheWrite  int64  `json:"cacheWrite"`
		}
		if json.Unmarshal(terminal.Usage, &usage) != nil || usage.Input == nil || usage.Output == nil || usage.TotalTokens == nil || *usage.Input < 0 || *usage.Output < 0 || *usage.TotalTokens < 0 || usage.CacheRead < 0 || usage.CacheWrite < 0 {
			return Result{}, errors.New("provider bridge returned invalid token usage")
		}
		result.Usage = &Usage{Input: *usage.Input, Output: *usage.Output, TotalTokens: *usage.TotalTokens, CacheRead: usage.CacheRead, CacheWrite: usage.CacheWrite}
	}
	if req.ToolsDisabled && len(result.ToolCalls) > 0 {
		return Result{}, errors.New("provider returned tools when disabled")
	}
	seen := map[string]bool{}
	for _, call := range result.ToolCalls {
		if seen[call.ID] {
			return Result{}, errors.New("provider returned duplicate tool ID")
		}
		seen[call.ID] = true
		if call.ID == "" || call.Name != "python_repl" {
			return Result{}, errors.New("provider returned unsupported tool call")
		}
		var args struct {
			Code *string `json:"code"`
		}
		decoder := json.NewDecoder(bytes.NewReader(call.Arguments))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&args) != nil || args.Code == nil {
			return Result{}, errors.New("provider returned incomplete Python arguments")
		}
	}
	return result, nil
}

// PruneRequestDumps deletes request dumps and leftover temporary files older than age.
func PruneRequestDumps(dir string, age time.Duration) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".tmp") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		if info.Mode().IsRegular() && time.Since(info.ModTime()) > age {
			if err = os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
