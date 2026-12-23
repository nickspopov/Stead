package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

func fixture[T any](t *testing.T, name string) T {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "localapi", "fixtures", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var value T
	if err = json.Unmarshal(data, &value); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return value
}

type submitCall struct {
	requestID, conversation, text, mode string
}

// fakeClient serves the gate0 fixtures from memory and records commands.
type fakeClient struct {
	mu         sync.Mutex
	info       localapi.Info
	roots      []localapi.Conversation
	children   []localapi.Conversation
	snapshots  map[string]localapi.Snapshot
	page       localapi.HistoryPage
	stopped    localapi.Receipt
	work       map[string]localapi.WorkTree
	jobs       localapi.JobList
	shells     map[string]localapi.ShellList
	tail       localapi.ShellTail
	timings    localapi.Timings
	runEvents  localapi.RunEvents
	memTree    localapi.MemoryListing
	memFile    localapi.MemoryFile
	catalog    localapi.ModelCatalog
	receipt    localapi.Receipt
	commandErr error
	lookup     map[string]localapi.Receipt
	lookupErr  error

	calls   map[string]int
	submits []submitCall
	goals   []string
	stops   []submitCall
	creates []localapi.CreateConversationPayload
	models  []localapi.ModelSelection
	lookups []string
	trees   []string
	befores []int64
	memArgs [][2]string
}

func newFake(t *testing.T) *fakeClient {
	snapshot := fixture[localapi.Snapshot](t, "snapshot")
	list := fixture[localapi.ConversationList](t, "conversations")
	work := fixture[localapi.WorkTree](t, "work")
	children := []localapi.Conversation{}
	for _, a := range work.Agents {
		children = append(children, localapi.Conversation{ID: a.ID, Name: a.Name, Title: a.Name, Origin: localapi.OriginChild, ParentID: a.ParentID})
	}
	slack := snapshot
	slack.Conversation = list.Conversations[1]
	slack.Rows = snapshot.Rows[:1]
	slack.HasMore = false
	child := snapshot
	child.Conversation = children[0]
	child.Rows = snapshot.Rows[1:3]
	child.HasMore = false
	return &fakeClient{
		info:      fixture[localapi.Info](t, "info"),
		roots:     list.Conversations,
		children:  children,
		snapshots: map[string]localapi.Snapshot{snapshot.Conversation.ID: snapshot, slack.Conversation.ID: slack, child.Conversation.ID: child},
		page:      fixture[localapi.HistoryPage](t, "history"),
		stopped:   fixture[localapi.Receipt](t, "receipt_stop"),
		work:      map[string]localapi.WorkTree{work.RootID: work},
		jobs:      fixture[localapi.JobList](t, "jobs"),
		shells:    map[string]localapi.ShellList{snapshot.Conversation.ID: fixture[localapi.ShellList](t, "shells")},
		tail:      fixture[localapi.ShellTail](t, "shell_tail"),
		timings:   fixture[localapi.Timings](t, "timings"),
		runEvents: fixture[localapi.RunEvents](t, "run_events"),
		memTree:   fixture[localapi.MemoryListing](t, "memory_tree"),
		memFile:   fixture[localapi.MemoryFile](t, "memory_file"),
		catalog:   fixture[localapi.ModelCatalog](t, "models"),
		receipt:   fixture[localapi.Receipt](t, "receipt_input"),
		lookup:    map[string]localapi.Receipt{},
		calls:     map[string]int{},
	}
}

var errTransport = errors.New("dial unix: connection refused")

func init() { lookupDelay = 10 * time.Millisecond }

func (f *fakeClient) call(name string) {
	f.mu.Lock()
	f.calls[name]++
	f.mu.Unlock()
}

func (f *fakeClient) count(name string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[name]
}

func (f *fakeClient) Info(context.Context) (localapi.Info, error) {
	f.call("info")
	return f.info, nil
}

// limit enforces the advertised server bounds like the daemon does.
func (f *fakeClient) limit(n, most int) error {
	if n < 1 || n > most {
		return &localclient.Error{Status: 400, Code: localapi.CodeInvalidRequest, Message: "limit out of range"}
	}
	return nil
}

func (f *fakeClient) Conversations(_ context.Context, origin string, limit int, _ string) (localapi.ConversationList, error) {
	f.call("conversations")
	if err := f.limit(limit, f.info.Limits.MaxPageRows); err != nil {
		return localapi.ConversationList{}, err
	}
	if origin == localapi.OriginChild {
		return localapi.ConversationList{Conversations: f.children}, nil
	}
	return localapi.ConversationList{Conversations: f.roots}, nil
}

func (f *fakeClient) CreateConversation(_ context.Context, requestID string, c localapi.CreateConversationPayload) (localapi.Receipt, error) {
	f.call("create")
	f.mu.Lock()
	f.creates = append(f.creates, c)
	f.mu.Unlock()
	name := c.Name
	if f.commandErr != nil {
		return localapi.Receipt{}, f.commandErr
	}
	id := fmt.Sprintf("new%029d", len(f.creates))
	conv := localapi.Conversation{ID: id, Name: name, Title: name, Origin: localapi.OriginLocal, Writable: true}
	f.roots = append([]localapi.Conversation{conv}, f.roots...)
	f.snapshots[id] = localapi.Snapshot{Version: "d1a5e7c0ffee4b2a:1300", Conversation: conv, Rows: []localapi.Row{}}
	return localapi.Receipt{RequestID: requestID, CommandID: "cmd-create", Type: localapi.CommandConversationCreate, ConversationID: id, Status: localapi.ReceiptSettled}, nil
}

func (f *fakeClient) Snapshot(_ context.Context, id string, limit int) (localapi.Snapshot, error) {
	f.call("snapshot")
	if err := f.limit(limit, f.info.Limits.MaxPageRows); err != nil {
		return localapi.Snapshot{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.snapshots[id]
	if !ok {
		return s, &localclient.Error{Status: 404, Code: localapi.CodeNotFound}
	}
	return s, nil
}

func (f *fakeClient) History(_ context.Context, _ string, before int64, limit int) (localapi.HistoryPage, error) {
	f.call("history")
	if err := f.limit(limit, f.info.Limits.MaxPageRows); err != nil {
		return localapi.HistoryPage{}, err
	}
	f.befores = append(f.befores, before)
	return f.page, nil
}

func (f *fakeClient) Submit(_ context.Context, requestID, conv, text, mode string) (localapi.Receipt, error) {
	f.call("submit")
	f.mu.Lock()
	f.submits = append(f.submits, submitCall{requestID, conv, text, mode})
	f.mu.Unlock()
	if f.commandErr != nil {
		return localapi.Receipt{}, f.commandErr
	}
	r := f.receipt
	r.RequestID, r.ConversationID, r.Mode = requestID, conv, mode
	f.mu.Lock()
	f.lookup[requestID] = r // the daemon bound this request ID
	f.mu.Unlock()
	return r, nil
}

func (f *fakeClient) SubmitGoal(ctx context.Context, requestID, conv, text, mode string, _ int64, replaces string) (localapi.Receipt, error) {
	f.goals = append(f.goals, "set "+text+replaces)
	return f.Submit(ctx, requestID, conv, text, mode)
}

func (f *fakeClient) GoalCommand(_ context.Context, requestID, kind, conv, goal string) (localapi.Receipt, error) {
	f.goals = append(f.goals, kind+" "+goal)
	return localapi.Receipt{RequestID: requestID, Type: kind, ConversationID: conv, Status: localapi.ReceiptSettled}, f.commandErr
}

func (f *fakeClient) Stop(_ context.Context, requestID, conv, run string) (localapi.Receipt, error) {
	f.call("stop")
	f.stops = append(f.stops, submitCall{requestID: requestID, conversation: conv, text: run})
	if f.commandErr != nil {
		return localapi.Receipt{}, f.commandErr
	}
	return f.stopped, nil
}

func (f *fakeClient) SetModel(_ context.Context, requestID, conv, provider, model, thinking string) (localapi.Receipt, error) {
	f.call("model_set")
	f.mu.Lock()
	f.models = append(f.models, localapi.ModelSelection{Provider: provider, Model: model, Thinking: thinking})
	f.mu.Unlock()
	if f.commandErr != nil {
		return localapi.Receipt{}, f.commandErr
	}
	return localapi.Receipt{RequestID: requestID, CommandID: "cmd-model", Type: localapi.CommandModelSet, ConversationID: conv, Status: localapi.ReceiptSettled}, nil
}

func (f *fakeClient) Models(context.Context) (localapi.ModelCatalog, error) {
	f.call("models")
	return f.catalog, nil
}

func (f *fakeClient) Receipt(_ context.Context, requestID string) (localapi.Receipt, error) {
	f.call("receipt")
	f.lookups = append(f.lookups, requestID)
	if f.lookupErr != nil {
		return localapi.Receipt{}, f.lookupErr
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r, ok := f.lookup[requestID]; ok {
		return r, nil
	}
	return localapi.Receipt{}, &localclient.Error{Status: 404, Code: localapi.CodeNotFound}
}

func (f *fakeClient) Work(_ context.Context, root string) (localapi.WorkTree, error) {
	f.call("work")
	f.trees = append(f.trees, root)
	if tree, ok := f.work[root]; ok {
		return tree, nil
	}
	return localapi.WorkTree{RootID: root}, nil
}

func (f *fakeClient) Jobs(context.Context, string) (localapi.JobList, error) {
	f.call("jobs")
	return f.jobs, nil
}

func (f *fakeClient) Shells(_ context.Context, conv string) (localapi.ShellList, error) {
	f.call("shells")
	return f.shells[conv], nil
}

func (f *fakeClient) ShellTail(_ context.Context, _, _ string, lines int) (localapi.ShellTail, error) {
	f.call("tail")
	if err := f.limit(lines, f.info.Limits.MaxShellTailLines); err != nil {
		return localapi.ShellTail{}, err
	}
	return f.tail, nil
}

func (f *fakeClient) Timings(_ context.Context, _ string, last int) (localapi.Timings, error) {
	f.call("timings")
	if err := f.limit(last, f.info.Limits.MaxTimingRuns); err != nil {
		return localapi.Timings{}, err
	}
	return f.timings, nil
}

func (f *fakeClient) RunEvents(context.Context, string, string) (localapi.RunEvents, error) {
	f.call("run_events")
	return f.runEvents, nil
}

func (f *fakeClient) MemoryTree(_ context.Context, revision, dir string) (localapi.MemoryListing, error) {
	f.call("memory_tree")
	f.memArgs = append(f.memArgs, [2]string{revision, dir})
	listing := f.memTree
	if dir != "" {
		listing.Dir = dir
		listing.Index = nil
		listing.Entries = []localapi.MemoryEntry{{Path: dir + "sam.md", Description: "Sam"}}
	}
	return listing, nil
}

func (f *fakeClient) MemoryFile(_ context.Context, _, path string) (localapi.MemoryFile, error) {
	f.call("memory_file")
	file := f.memFile
	file.Path = path
	return file, nil
}

// Subscribe is unused: tests deliver updates to Update directly.
func (f *fakeClient) Subscribe(context.Context, string) <-chan localclient.Update {
	return nil
}
