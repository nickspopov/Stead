package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/tasks"
)

func (e *Engine) taskCapability(ctx context.Context, conversation, method string, args json.RawMessage) (json.RawMessage, error) {
	if e.Tasks == nil {
		return nil, errors.New("task service unavailable")
	}
	var a struct {
		Name            string           `json:"name"`
		Prompt          string           `json:"prompt"`
		Provider        string           `json:"provider"`
		Model           string           `json:"model"`
		Thinking        string           `json:"thinking"`
		Role            string           `json:"role"`
		CWD             string           `json:"cwd"`
		Memory          string           `json:"memory"`
		CacheRetention  string           `json:"cache_retention"`
		NativeTools     []string         `json:"native_tools"`
		RecipientID     string           `json:"recipient_id"`
		DedupKey        string           `json:"dedup_key"`
		Text            string           `json:"text"`
		ChildID         string           `json:"child_id"`
		Target          string           `json:"target"`
		Targets         []string         `json:"targets"`
		TimeoutMS       int              `json:"timeout_ms"`
		JobID           string           `json:"job_id"`
		OccurrenceID    string           `json:"occurrence_id"`
		Kind            string           `json:"kind"`
		DeliveryMode    string           `json:"delivery_mode"`
		Cron            string           `json:"cron"`
		Timezone        string           `json:"timezone"`
		At              string           `json:"at"`
		Destination     string           `json:"destination"`
		IntervalSeconds float64          `json:"interval_seconds"`
		Limit           int              `json:"limit"`
		MaxChars        int              `json:"max_chars"`
		Watch           *tasks.WatchSpec `json:"watch"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&a); err != nil {
		return nil, argumentError{err}
	}
	switch method {
	case "agents.send", "agents.broadcast":
		if a.DeliveryMode != "" {
			return nil, errors.New(method + ": delivery_mode is not supported")
		}
	case "jobs.update", "jobs.pause", "jobs.resume", "jobs.cancel", "jobs.occurrences":
		if err := e.Tasks.AuthorizeJob(ctx, conversation, a.JobID); err != nil {
			return nil, err
		}
	case "jobs.cancel_occurrence":
		if err := e.Tasks.AuthorizeOccurrence(ctx, conversation, a.OccurrenceID); err != nil {
			return nil, err
		}
	}
	var value any
	var err error
	switch method {
	case "agents.spawn":
		prompt, options := a.Prompt, tasks.AgentOptions{Provider: a.Provider, Model: a.Model, Thinking: a.Thinking, WorkingDirectory: a.CWD, Memory: a.Memory, CacheRetention: a.CacheRetention, NativeTools: a.NativeTools}
		if a.Role != "" {
			prompt, options, err = e.applyRole(ctx, conversation, a.Role, prompt, options)
		}
		if err == nil && prompt != "" {
			prompt = labelled(taskFromParentLabel, prompt)
		}
		if err == nil {
			value, err = e.Tasks.SpawnWithOptions(ctx, conversation, a.Name, prompt, options)
		}
	case "agents.list":
		var children []tasks.Agent
		if children, err = e.Tasks.Collect(ctx, conversation); err == nil {
			value, err = e.listedAgents(ctx, conversation, children)
		}
	case "agents.collect":
		if a.TimeoutMS < 0 || a.TimeoutMS > 30000 {
			return nil, errors.New("agents.collect: timeout_ms must be 0..30000")
		}
		value, err = e.Tasks.CollectTargets(ctx, conversation, a.Targets, time.Duration(a.TimeoutMS)*time.Millisecond)
	case "agents.rename":
		value, err = e.Tasks.Rename(ctx, conversation, a.ChildID, a.Name)
	case "agents.delete":
		err = e.Tasks.Delete(ctx, conversation, a.ChildID)
		value = "deleted"
	case "agents.broadcast":
		value, err = e.broadcast(ctx, conversation, a.DedupKey, a.Text)
	case "agents.family":
		var family []tasks.Agent
		if family, err = e.Tasks.Family(ctx, conversation); err == nil {
			value, err = e.listedAgents(ctx, conversation, family)
		}
	case "agents.observe":
		value, err = e.Tasks.Observe(ctx, conversation, a.Target)
	case "agents.recent_messages":
		value, err = e.taskRecentMessages(ctx, conversation, a.Target, a.Limit, a.MaxChars)
	case "agents.progress":
		err = e.Tasks.Progress(ctx, conversation, a.Text)
		value = "saved"
	case "agents.send":
		text := a.Text
		if text != "" {
			text, err = e.agentMessage(ctx, conversation, a.RecipientID, text)
		}
		if err == nil {
			value, err = e.Tasks.Send(ctx, conversation, a.RecipientID, a.DedupKey, text)
		}
	case "agents.cancel":
		err = e.Tasks.Cancel(ctx, conversation, a.ChildID)
		value = "cancel requested"
	case "jobs.schedule", "jobs.update":
		at := time.Time{}
		if a.At != "" {
			at, err = time.Parse(time.RFC3339, a.At)
			if err != nil {
				return nil, err
			}
		}
		missed := "run_once"
		if a.Kind == "heartbeat" {
			resident, residentErr := e.Store.IsResident(ctx, conversation)
			if residentErr != nil {
				return nil, residentErr
			}
			// A Resident heartbeat is a turn that may stay silent: it never runs as
			// catch-up after sleep or restart and the host posts nothing for it.
			if resident {
				if a.Destination != "" {
					return nil, errors.New(method + ": a Resident heartbeat has no destination; send what must be seen explicitly")
				}
				missed = "skip"
			}
			// UpdateJob keeps a stored destination when the spec has none.
			if resident && method == "jobs.update" {
				jobs, jobsErr := e.Tasks.AgentJobs(ctx, conversation)
				if jobsErr != nil {
					return nil, jobsErr
				}
				for _, j := range jobs {
					if j.ID == a.JobID && j.Destination != "" {
						return nil, errors.New("jobs.update: this job has a destination; cancel it and schedule the Resident heartbeat")
					}
				}
			}
		}
		if a.Destination == "" && missed == "run_once" {
			// A subagent has no transport; its job results stay in its own conversation.
			_, isChild, parentErr := e.Tasks.Parent(ctx, conversation)
			if parentErr != nil {
				return nil, parentErr
			}
			if !isChild {
				a.Destination = conversation
				// A job scheduled by a run that answers locally stays local.
				if d, ok := tasks.RunDestination(ctx, conversation); ok {
					a.Destination = d
				}
			}
		}
		if a.Timezone == "" {
			a.Timezone = "UTC"
		}
		spec := tasks.JobSpec{Name: a.Name, Prompt: a.Prompt, ConversationID: conversation, Destination: a.Destination, Timezone: a.Timezone, At: at, Interval: time.Duration(a.IntervalSeconds * float64(time.Second)), Kind: a.Kind, Cron: a.Cron, Watch: a.Watch, DeliveryMode: a.DeliveryMode, MissedPolicy: missed, OverlapPolicy: "skip", DSTPolicy: "cron_standard"}
		if method == "jobs.update" {
			value, err = e.Tasks.UpdateJob(ctx, a.JobID, spec)
		} else {
			value, err = e.Tasks.Schedule(ctx, spec)
		}
	case "jobs.list":
		value, err = e.Tasks.AgentJobs(ctx, conversation)
	case "jobs.pause":
		err = e.Tasks.PauseJob(ctx, a.JobID)
		value = "paused"
	case "jobs.resume":
		err = e.Tasks.ResumeJob(ctx, a.JobID)
		value = "resumed"
	case "jobs.cancel":
		err = e.Tasks.CancelJob(ctx, a.JobID)
		value = "cancelled schedule; active occurrence may still be running"
	case "jobs.occurrences":
		value, err = e.Tasks.Occurrences(ctx, a.JobID)
	case "jobs.cancel_occurrence":
		err = e.Tasks.CancelOccurrence(ctx, a.OccurrenceID)
		value = "cancel requested"
	default:
		return nil, errors.New("unknown task capability")
	}
	if err != nil {
		return nil, err
	}
	switch result := value.(type) {
	case tasks.Agent:
		if err = e.enrichAgentActivity(ctx, &result); err != nil {
			return nil, err
		}
		value = result
	case []tasks.Agent:
		for i := range result {
			if err = e.enrichAgentActivity(ctx, &result[i]); err != nil {
				return nil, err
			}
		}
		value = result
	}
	raw, err := json.Marshal(value)
	if err == nil && method == "agents.collect" && len(a.Targets) != 1 && len(raw) > kernel.MaxHostBytes {
		return nil, fmt.Errorf("agents.collect: the full results are too large together (%d bytes, limit %d); name fewer children in targets, by ID or name; agents.list shows them", len(raw), kernel.MaxHostBytes)
	}
	return raw, err
}
