package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// The methods below are the whole JavaScript surface besides Home, ChooseHome
// and Profiles. Each forwards to one localclient call; profile-scoped methods
// take the profile id first and the daemon rejects unknown profiles. The daemon
// validates scope, writability and limits.

func (a *App) Info() (Reply[localapi.Info], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.Info, error) { return c.Info(ctx) })
}

func (a *App) Models() (Reply[localapi.ModelCatalog], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.ModelCatalog, error) { return c.Models(ctx) })
}

// ContextSizes lists the context sizes of the agent's models; refresh may ask
// the provider first and take seconds.
func (a *App) ContextSizes(profile string, refresh bool) (Reply[localapi.ContextSizes], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ContextSizes, error) {
		return c.ContextSizes(ctx, refresh)
	})
}

// SetContextSize chooses a model's standard or maximum size for the agent.
func (a *App) SetContextSize(profile, provider, model, size string) (Reply[localapi.ContextSizes], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ContextSizes, error) {
		return c.SetContextSize(ctx, provider, model, size)
	})
}

func (a *App) HostResources() (Reply[localapi.HostResources], error) {
	return call(a, "", func(ctx context.Context, c *localclient.Client) (localapi.HostResources, error) {
		return c.HostResources(ctx)
	})
}

func (a *App) Conversations(profile, origin string, limit int, cursor string) (Reply[localapi.ConversationList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ConversationList, error) {
		return c.Conversations(ctx, origin, limit, cursor)
	})
}

func (a *App) CreateConversation(profile, requestID string, conversation localapi.CreateConversationPayload) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.CreateConversation(ctx, requestID, conversation)
	})
}

func (a *App) Snapshot(profile, conversationID string, limit int) (Reply[localapi.Snapshot], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Snapshot, error) {
		return c.Snapshot(ctx, conversationID, limit)
	})
}

func (a *App) History(profile, conversationID string, beforeMessageID int64, limit int) (Reply[localapi.HistoryPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.HistoryPage, error) {
		return c.History(ctx, conversationID, beforeMessageID, limit)
	})
}

func (a *App) HistoryAfter(profile, conversationID string, afterMessageID int64, limit int) (Reply[localapi.HistoryPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.HistoryPage, error) {
		return c.HistoryAfter(ctx, conversationID, afterMessageID, limit)
	})
}

// Submit sends input; attachmentIDs are files staged by ChooseAttachments,
// StageDropped or StageClipboardFile (follow_up only, the daemon checks).
// replyTo is the m:<message id> of the agent message an input of an ordinary
// conversation replies to, "" for none.
func (a *App) Submit(profile, requestID, conversationID, text, mode string, attachmentIDs []string, replyTo string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		payload, err := json.Marshal(localapi.InputPayload{Text: text, Mode: mode, AttachmentIDs: attachmentIDs, ReplyTo: replyTo})
		if err != nil {
			return localapi.Receipt{}, err
		}
		return c.Command(ctx, localapi.Command{RequestID: requestID, Type: localapi.CommandInputSubmit, ConversationID: conversationID, Payload: payload})
	})
}

func (a *App) Stop(profile, requestID, conversationID, expectedRunID string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.Stop(ctx, requestID, conversationID, expectedRunID)
	})
}

func (a *App) Receipt(profile, requestID string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.Receipt(ctx, requestID)
	})
}

func (a *App) Work(profile, rootID string) (Reply[localapi.WorkTree], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.WorkTree, error) {
		return c.Work(ctx, rootID)
	})
}

func (a *App) Jobs(profile string) (Reply[localapi.JobList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.JobList, error) { return c.Jobs(ctx, "") })
}

func (a *App) Shells(profile, conversationID string) (Reply[localapi.ShellList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ShellList, error) {
		return c.Shells(ctx, conversationID)
	})
}

func (a *App) ShellTail(profile, conversationID, shellID string, lines int) (Reply[localapi.ShellTail], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ShellTail, error) {
		return c.ShellTail(ctx, conversationID, shellID, lines)
	})
}

func (a *App) Kernel(profile, conversationID string) (Reply[localapi.KernelSummary], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.KernelSummary, error) {
		return c.Kernel(ctx, conversationID)
	})
}

func (a *App) Timings(profile, conversationID string, last int) (Reply[localapi.Timings], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Timings, error) {
		return c.Timings(ctx, conversationID, last)
	})
}

func (a *App) MemoryTree(profile, revision, dir string) (Reply[localapi.MemoryListing], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemoryListing, error) {
		return c.MemoryTree(ctx, revision, dir)
	})
}

func (a *App) MemoryStats(profile, revision string) (Reply[localapi.MemoryStats], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemoryStats, error) {
		return c.MemoryStats(ctx, revision)
	})
}

func (a *App) MemoryFile(profile, revision, path string) (Reply[localapi.MemoryFile], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemoryFile, error) {
		return c.MemoryFile(ctx, revision, path)
	})
}

// MemoryHistory pages the versions of one memory file at a pinned revision (read-only).
func (a *App) MemoryHistory(profile, revision, path, cursor string, limit int) (Reply[localapi.MemoryHistory], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemoryHistory, error) {
		return c.MemoryHistory(ctx, revision, path, cursor, limit)
	})
}

// MemoryVersion reads a memory file at a commit beside its previous version (read-only).
func (a *App) MemoryVersion(profile, revision, commit, path string) (Reply[localapi.MemoryVersionPair], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemoryVersionPair, error) {
		return c.MemoryVersion(ctx, revision, commit, path)
	})
}

func (a *App) Model(profile, conversationID string) (Reply[localapi.ModelState], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ModelState, error) {
		return c.Model(ctx, conversationID)
	})
}

func (a *App) SetModel(profile, requestID, conversationID, provider, model, thinking string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.SetModel(ctx, requestID, conversationID, provider, model, thinking)
	})
}

// NativeTools lists the claude CLI's own tools.
func (a *App) NativeTools(profile string) (Reply[localapi.NativeToolList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.NativeToolList, error) {
		return c.NativeTools(ctx)
	})
}

// NativeConnectors lists the connectors of the owner's Claude account, which
// takes several seconds.
func (a *App) NativeConnectors(profile string) (Reply[localapi.NativeToolList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.NativeToolList, error) {
		return c.NativeConnectors(ctx)
	})
}

func (a *App) SetNativeTool(profile, requestID, conversationID, tool string, on bool) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.SetNativeTool(ctx, requestID, conversationID, tool, on)
	})
}

// Capabilities (API-6): what a run started now would load, the context
// budget, skills, MCP and per-call usage.

func (a *App) Runtime(profile, conversationID string) (Reply[localapi.RuntimeReport], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.RuntimeReport, error) {
		return c.Runtime(ctx, conversationID)
	})
}

// Content pages through the full value of a bounded transcript field.
func (a *App) Content(profile, conversationID string, messageID int64, field string, offset, limit int) (Reply[localapi.ContentPage], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ContentPage, error) {
		return c.Content(ctx, conversationID, messageID, field, offset, limit)
	})
}

func (a *App) Context(profile, conversationID string) (Reply[localapi.ContextState], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ContextState, error) {
		return c.Context(ctx, conversationID)
	})
}

func (a *App) Skills(profile, conversationID string) (Reply[localapi.SkillList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.SkillList, error) {
		return c.Skills(ctx, conversationID)
	})
}

func (a *App) Skill(profile, conversationID, name string) (Reply[localapi.SkillFile], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.SkillFile, error) {
		return c.Skill(ctx, conversationID, name)
	})
}

func (a *App) MCPConnections(profile string) (Reply[localapi.MCPConnectionList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MCPConnectionList, error) {
		return c.MCPConnections(ctx)
	})
}

// MCPTools contacts the MCP server; the page calls it when the owner looks at the connections.
func (a *App) MCPTools(profile, connectionID string) (Reply[localapi.MCPToolList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MCPToolList, error) {
		return c.MCPTools(ctx, connectionID)
	})
}

// SwitchMCP turns one tool, one group or a whole server on or off.
func (a *App) SwitchMCP(profile string, w localapi.MCPSwitch) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.SwitchMCP(ctx, w)
	})
}

func (a *App) RunEvents(profile, conversationID, runID string) (Reply[localapi.RunEvents], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.RunEvents, error) {
		return c.RunEvents(ctx, conversationID, runID)
	})
}

func (a *App) RequestCompaction(profile, requestID, conversationID, focus string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.Compact(ctx, requestID, conversationID, focus)
	})
}

// Jobs (API-9a): occurrence history and pause/resume/cancel. action is
// "pause", "resume" or "cancel"; the daemon rejects anything else.

func (a *App) Occurrences(profile, jobID string) (Reply[localapi.OccurrenceList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.OccurrenceList, error) {
		return c.Occurrences(ctx, jobID)
	})
}

func (a *App) JobControl(profile, requestID, jobID, action string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.ControlJob(ctx, requestID, "job."+action, jobID)
	})
}

// RenameConversation renames a local root; the daemon refuses children, Slack and legacy roots.
func (a *App) RenameConversation(profile, requestID, conversationID, name string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.Rename(ctx, requestID, conversationID, name)
	})
}

// SetConversationBackground toggles whether an ordinary root conversation is in Background.
func (a *App) SetConversationBackground(profile, requestID, conversationID string, background bool) (Reply[localapi.Receipt], error) {
	reply, err := call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.SetBackground(ctx, requestID, conversationID, background)
	})
	if err == nil && background && reply.Data.Status == localapi.ReceiptSettled {
		a.mu.Lock()
		a.notices.cancelConversation(profile, conversationID)
		a.mu.Unlock()
	}
	return reply, err
}

// PinConversation pins or unpins one root conversation for every client.
func (a *App) PinConversation(profile, requestID, conversationID string, pinned bool) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.Pin(ctx, requestID, conversationID, pinned)
	})
}

// ImportPins hands over the pins this page kept before they were shared.
func (a *App) ImportPins(profile string, conversationIDs []string) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.ImportPins(ctx, conversationIDs)
	})
}

// Seen reports what of a conversation the page showed the owner; the daemon
// tells every client when that is news.
func (a *App) Seen(profile, conversationID string, report localapi.SeenReport) (Reply[struct{}], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (struct{}, error) {
		return struct{}{}, c.Seen(ctx, conversationID, report)
	})
}

// ReminderDone and ReminderSnooze answer a due reminder's showing; until is RFC3339.
func (a *App) ReminderDone(profile, requestID, conversationID, reminderID string, revision int64) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.ReminderDone(ctx, requestID, conversationID, reminderID, revision)
	})
}

// ReminderKickOff submits a reminder's text as the owner's message, which closes it.
func (a *App) ReminderKickOff(profile, requestID, conversationID, reminderID string, revision int64, mode string, epoch int64) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.ReminderKickOff(ctx, requestID, conversationID, reminderID, revision, mode, epoch)
	})
}

func (a *App) ReminderSnooze(profile, requestID, conversationID, reminderID string, revision int64, until string) (Reply[localapi.Receipt], error) {
	at, err := time.Parse(time.RFC3339, until)
	if err != nil {
		return Reply[localapi.Receipt]{}, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "until must be an RFC3339 time"})
	}
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.ReminderSnooze(ctx, requestID, conversationID, reminderID, revision, at)
	})
}

// Background work (API-8): profile-wide trees and shells, stop one subagent,
// cancel listed queued inputs.

func (a *App) ProfileWork(profile string) (Reply[localapi.ProfileWork], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ProfileWork, error) {
		return c.ProfileWork(ctx)
	})
}

func (a *App) ProfileShells(profile string) (Reply[localapi.ShellList], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.ShellList, error) {
		return c.ProfileShells(ctx)
	})
}

func (a *App) CancelAgent(profile, requestID, conversationID, childID string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.CancelAgent(ctx, requestID, conversationID, childID)
	})
}

func (a *App) CancelQueued(profile, requestID, conversationID string, workIDs []string) (Reply[localapi.Receipt], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.Receipt, error) {
		return c.CancelQueued(ctx, requestID, conversationID, workIDs)
	})
}

// Search (API-9c): message text across the profile and committed memory.

func (a *App) Search(profile, query string, limit int) (Reply[localapi.SearchResults], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.SearchResults, error) {
		return c.Search(ctx, query, limit)
	})
}

func (a *App) MemorySearch(profile, query, revision string) (Reply[localapi.MemorySearchResults], error) {
	return call(a, profile, func(ctx context.Context, c *localclient.Client) (localapi.MemorySearchResults, error) {
		return c.MemorySearch(ctx, query, revision)
	})
}
