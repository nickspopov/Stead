package engine

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/tasks"
	"time"
)

func (e *Engine) processCapability(ctx context.Context, owner, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.Processes == nil {
		return nil, errors.New("managed shell service unavailable")
	}
	var a struct {
		ID           string            `json:"id"`
		Command      string            `json:"command"`
		Cwd          string            `json:"cwd"`
		Env          map[string]string `json:"env"`
		Persistent   bool              `json:"persistent"`
		YieldSeconds *float64          `json:"yield_seconds"`
		GraceSeconds *float64          `json:"grace_seconds"`
		Lines        *int              `json:"lines"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	var value any
	var err error
	switch method {
	case "shell.start":
		s := e.get(owner)
		s.eventMu.Lock()
		defer s.eventMu.Unlock()
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		generation, loadErr := e.ProcessGeneration(ctx, owner)
		if loadErr != nil {
			return nil, loadErr
		}
		options := processes.Options{Cwd: a.Cwd, Env: mergeShellEnv(e.Config.ShellEnv, a.Env), Persistent: a.Persistent, Generation: generation}
		// The [bash-done] follow-up reports where the starting run answers.
		if d, ok := tasks.RunDestination(ctx, owner); ok {
			options.Destination = &d
		}
		options.OriginRequestID = tasks.RunOrigin(ctx, owner)
		value, err = e.Processes.Start(ctx, owner, a.Command, options)
	case "shell.poll":
		value, err = e.Processes.Poll(ctx, owner, a.ID)
	case "shell.wait":
		seconds := 10.0
		if a.YieldSeconds != nil {
			seconds = *a.YieldSeconds
		}
		if seconds < 0 || seconds > maxYieldSeconds {
			return nil, errors.New("yield_seconds must be 0..15; for longer work end the turn: [bash-done] wakes this conversation when the command finishes")
		}
		value, err = e.Processes.Await(ctx, owner, a.ID, time.Duration(seconds*float64(time.Second)))
	case "shell.output":
		output, outputErr := e.Processes.Output(ctx, owner, a.ID)
		if outputErr != nil {
			return nil, outputErr
		}
		if err = e.observeTerminalProcess(ctx, owner, a.ID); err != nil {
			return nil, err
		}
		return boundedShellOutput(output)
	case "shell.tail":
		lines := 50
		if a.Lines != nil {
			lines = *a.Lines
		}
		text, tailErr := e.Processes.Tail(ctx, owner, a.ID, lines)
		if tailErr != nil {
			return nil, tailErr
		}
		captured, captureErr := e.Processes.Output(ctx, owner, a.ID)
		if captureErr != nil {
			return nil, captureErr
		}
		if err = e.observeTerminalProcess(ctx, owner, a.ID); err != nil {
			return nil, err
		}
		return boundedShellTail(text, captured.Truncated)
	case "shell.kill":
		seconds := 5.0
		if a.GraceSeconds != nil {
			seconds = *a.GraceSeconds
		}
		if seconds < 0 || seconds > 300 {
			return nil, errors.New("grace_seconds must be 0..300")
		}
		value, err = e.Processes.Kill(ctx, owner, a.ID, time.Duration(seconds*float64(time.Second)))
	case "shell.list":
		var handles []processes.Handle
		if handles, err = e.Processes.List(ctx, owner); err == nil {
			value = listedShells(handles)
		}
	default:
		return nil, errors.New("unknown shell operation")
	}
	if err != nil {
		return nil, err
	}
	if method == "shell.poll" || method == "shell.wait" || method == "shell.kill" {
		if handle, ok := value.(processes.Handle); ok && !handle.Running {
			if err = e.Processes.Observe(ctx, owner, handle.ID); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(value)
}

func (e *Engine) observeTerminalProcess(ctx context.Context, owner, id string) error {
	handle, err := e.Processes.Poll(ctx, owner, id)
	if err != nil {
		return err
	}
	if !handle.Running {
		return e.Processes.Observe(ctx, owner, id)
	}
	return nil
}

// Host results are measured after JSON escaping, not by raw output bytes.
// Leave room for bridge envelope metadata below the host payload limit.
const shellResultBudget = kernel.MaxHostBytes - 1024

// maxYieldSeconds bounds shell.wait: a longer wait holds the turn, and the host
// wakes the conversation with [bash-done] instead.
const maxYieldSeconds = 15

func boundedShellOutput(output processes.Output) (json.RawMessage, error) {
	for {
		raw, err := json.Marshal(output)
		if err != nil {
			return nil, err
		}
		if len(raw) <= shellResultBudget {
			return raw, nil
		}
		output.Truncated = true
		output.Stdout = output.Stdout[len(output.Stdout)/2:]
		output.Stderr = output.Stderr[len(output.Stderr)/2:]
		output.Combined = output.Combined[len(output.Combined)/2:]
	}
}

type shellTailResult struct {
	Output    string `json:"output"`
	Truncated bool   `json:"truncated"`
}

func boundedShellTail(text string, truncated bool) (json.RawMessage, error) {
	result := shellTailResult{Output: text, Truncated: truncated}
	for {
		raw, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		if len(raw) <= shellResultBudget {
			return raw, nil
		}
		result.Truncated = true
		result.Output = result.Output[len(result.Output)/2:]
	}
}

func init() {
	registerCapabilities(
		Capability{"shell.start", "Start a managed local bash command; returns immediately. Fresh shell, explicit cwd/env (merged over profile shellEnv); persistent only for jobs that must survive runtime restart.", map[string]string{"command": "string required", "cwd": "absolute path", "env": "string map", "persistent": "bool default false"}},
		Capability{"shell.wait", "Wait at most yield_seconds; a running result does not cancel the command.", map[string]string{"id": "process handle ID", "yield_seconds": "number default 10, max 15; end the turn for longer work"}},
		Capability{"shell.poll", "Read current process state without waiting.", map[string]string{"id": "process ID"}},
		Capability{"shell.output", "Read bounded captured stdout/stderr and truncation flag.", map[string]string{"id": "process ID"}},
		Capability{"shell.tail", "Read bounded last output lines.", map[string]string{"id": "process ID", "lines": "integer default50"}},
		Capability{"shell.kill", "Terminate owned process and its descendants, escalate and reap.", map[string]string{"id": "process ID", "grace_seconds": "number default5"}},
		Capability{"shell.list", "List shell receipts owned by this conversation: every running one and the 100 that ended last, so a list with 100 ended ones may leave older ones out. A command over 300 characters is cut and says so; shell.poll with its id returns it whole, also for one left out.", map[string]string{}},
	)
}
