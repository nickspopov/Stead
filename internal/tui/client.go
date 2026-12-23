package tui

import (
	"context"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Client is the part of *localclient.Client the TUI uses. Tests supply an
// in-memory implementation.
type Client interface {
	Info(ctx context.Context) (localapi.Info, error)
	Conversations(ctx context.Context, origin string, limit int, cursor string) (localapi.ConversationList, error)
	CreateConversation(ctx context.Context, requestID string, conversation localapi.CreateConversationPayload) (localapi.Receipt, error)
	Snapshot(ctx context.Context, conversation string, limit int) (localapi.Snapshot, error)
	History(ctx context.Context, conversation string, before int64, limit int) (localapi.HistoryPage, error)
	Submit(ctx context.Context, requestID, conversation, text, mode string) (localapi.Receipt, error)
	SubmitGoal(ctx context.Context, requestID, conversation, text, mode string, epoch int64, replaces string) (localapi.Receipt, error)
	GoalCommand(ctx context.Context, requestID, kind, conversation, goal string) (localapi.Receipt, error)
	Stop(ctx context.Context, requestID, conversation, expectedRunID string) (localapi.Receipt, error)
	SetModel(ctx context.Context, requestID, conversation, provider, model, thinking string) (localapi.Receipt, error)
	Models(ctx context.Context) (localapi.ModelCatalog, error)
	Receipt(ctx context.Context, requestID string) (localapi.Receipt, error)
	Work(ctx context.Context, root string) (localapi.WorkTree, error)
	Jobs(ctx context.Context, conversation string) (localapi.JobList, error)
	Shells(ctx context.Context, conversation string) (localapi.ShellList, error)
	ShellTail(ctx context.Context, conversation, shellID string, lines int) (localapi.ShellTail, error)
	Timings(ctx context.Context, conversation string, last int) (localapi.Timings, error)
	RunEvents(ctx context.Context, conversation, runID string) (localapi.RunEvents, error)
	MemoryTree(ctx context.Context, revision, dir string) (localapi.MemoryListing, error)
	MemoryFile(ctx context.Context, revision, path string) (localapi.MemoryFile, error)
	// Subscribe streams events (conversation "" = all) and connection state
	// until ctx ends.
	Subscribe(ctx context.Context, conversation string) <-chan localclient.Update
}

var _ Client = (*localclient.Client)(nil)
