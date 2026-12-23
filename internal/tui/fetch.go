package tui

import (
	"crypto/rand"
	"encoding/hex"
	"errors"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// Fetch keys. At most one request per key is in flight; a request asked for
// while one is in flight runs once more after it returns.
const (
	keyInfo     = "info"
	keyConvs    = "conversations"
	keySnapshot = "snapshot"
	keyWork     = "work"
	keyJobs     = "jobs"
	keyShells   = "shells"
	keyTail     = "tail"
	keyTimings  = "timings"
	keyEvents   = "run_events"
	keyMemTree  = "memory_tree"
	keyMemFile  = "memory_file"
	keyModels   = "models"
)

const (
	conversationLimit = 50 // contract max_page_rows
	snapshotLimit     = 50
	timingRuns        = 30
	tailLines         = 200
	maxWorkRoots      = 16
)

type infoMsg struct {
	info localapi.Info
	err  error
}

type convsMsg struct {
	roots    []localapi.Conversation
	children []localapi.Conversation
	err      error
}

type snapshotMsg struct {
	conversation string
	snapshot     localapi.Snapshot
	err          error
}

type historyMsg struct {
	conversation string
	page         localapi.HistoryPage
	err          error
}

type workMsg struct {
	trees  []localapi.WorkTree
	shells []localapi.Shell
	err    error
}

type jobsMsg struct {
	jobs []localapi.Job
	err  error
}

type tailMsg struct {
	shellID string
	tail    localapi.ShellTail
	err     error
}

type timingsMsg struct {
	conversation string
	timings      localapi.Timings
	err          error
}

type runEventsMsg struct {
	runID  string
	events localapi.RunEvents
	err    error
}

type memTreeMsg struct {
	listing localapi.MemoryListing
	err     error
}

type memFileMsg struct {
	file localapi.MemoryFile
	err  error
}

type modelsMsg struct {
	catalog localapi.ModelCatalog
	err     error
}

// commandMsg is the answer to a create, submit, stop or model.set command, or to the
// receipt lookup of one whose answer was lost.
type commandMsg struct {
	requestID string
	lookup    bool
	receipt   localapi.Receipt
	err       error
}

type updateMsg struct {
	update localclient.Update
	open   bool
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "tui-" + hex.EncodeToString(b[:])
}

// rejection returns the daemon's definitive answer, or nil when err leaves
// the outcome unknown (transport failure).
func rejection(err error) *localclient.Error {
	var apiErr *localclient.Error
	if errors.As(err, &apiErr) {
		return apiErr
	}
	return nil
}

func (m *Model) waitUpdate() tea.Cmd {
	updates := m.updates
	if updates == nil {
		return nil
	}
	return func() tea.Msg {
		update, open := <-updates
		return updateMsg{update: update, open: open}
	}
}

// fetch starts the request for key unless one is in flight.
func (m *Model) fetch(key string) tea.Cmd {
	if m.inflight[key] {
		m.dirty[key] = true
		return nil
	}
	cmd := m.request(key)
	if cmd == nil {
		return nil
	}
	m.inflight[key] = true
	return cmd
}

// done marks key finished and repeats it when it was asked for meanwhile.
func (m *Model) done(key string) tea.Cmd {
	m.inflight[key] = false
	if m.dirty[key] {
		m.dirty[key] = false
		return m.fetch(key)
	}
	return nil
}

func (m *Model) request(key string) tea.Cmd {
	ctx, client := m.ctx, m.client
	switch key {
	case keyInfo:
		return func() tea.Msg {
			info, err := client.Info(ctx)
			return infoMsg{info, err}
		}
	case keyConvs:
		return func() tea.Msg {
			roots, err := client.Conversations(ctx, "", conversationLimit, "")
			if err != nil {
				return convsMsg{err: err}
			}
			children, err := client.Conversations(ctx, localapi.OriginChild, conversationLimit, "")
			return convsMsg{roots.Conversations, children.Conversations, err}
		}
	case keySnapshot:
		id := m.open
		if id == "" {
			return nil
		}
		return func() tea.Msg {
			snapshot, err := client.Snapshot(ctx, id, snapshotLimit)
			return snapshotMsg{id, snapshot, err}
		}
	case keyWork:
		roots := m.workRoots()
		return func() tea.Msg {
			var msg workMsg
			for _, root := range roots {
				tree, err := client.Work(ctx, root)
				if err != nil {
					return workMsg{err: err}
				}
				if len(tree.Agents) > 0 {
					msg.trees = append(msg.trees, tree)
				}
				shells, err := client.Shells(ctx, root)
				if err != nil {
					return workMsg{err: err}
				}
				msg.shells = append(msg.shells, shells.Shells...)
			}
			return msg
		}
	case keyJobs:
		return func() tea.Msg {
			jobs, err := client.Jobs(ctx, "")
			return jobsMsg{jobs.Jobs, err}
		}
	case keyTail:
		shell, ok := m.selectedShell()
		if !ok {
			return nil
		}
		return func() tea.Msg {
			tail, err := client.ShellTail(ctx, shell.ConversationID, shell.ID, tailLines)
			return tailMsg{shell.ID, tail, err}
		}
	case keyTimings:
		id := m.healthConversation()
		if id == "" {
			return nil
		}
		return func() tea.Msg {
			timings, err := client.Timings(ctx, id, timingRuns)
			return timingsMsg{id, timings, err}
		}
	case keyEvents:
		id, run := m.healthConversation(), m.selectedRun()
		if id == "" || run == "" {
			return nil
		}
		return func() tea.Msg {
			events, err := client.RunEvents(ctx, id, run)
			return runEventsMsg{run, events, err}
		}
	case keyMemTree:
		revision, dir := m.mem.revision, m.mem.dir
		return func() tea.Msg {
			listing, err := client.MemoryTree(ctx, revision, dir)
			return memTreeMsg{listing, err}
		}
	case keyModels:
		return func() tea.Msg {
			catalog, err := client.Models(ctx)
			return modelsMsg{catalog, err}
		}
	case keyMemFile:
		revision, path := m.mem.revision, m.mem.path
		if path == "" {
			return nil
		}
		return func() tea.Msg {
			file, err := client.MemoryFile(ctx, revision, path)
			return memFileMsg{file, err}
		}
	}
	return nil
}

func (m *Model) submitCmd(p *pending) tea.Cmd {
	ctx, client, p2 := m.ctx, m.client, *p
	return func() tea.Msg {
		var receipt localapi.Receipt
		var err error
		switch p2.kind {
		case localapi.CommandConversationCreate:
			receipt, err = client.CreateConversation(ctx, p2.requestID, localapi.CreateConversationPayload{Name: p2.text, CWD: p2.cwd,
				Provider: p2.model.Provider, Model: p2.model.Model, Thinking: p2.model.Thinking})
		case localapi.CommandInputSubmit:
			if p2.goal {
				receipt, err = client.SubmitGoal(ctx, p2.requestID, p2.conversation, p2.text, p2.mode, 0, "")
				break
			}
			receipt, err = client.Submit(ctx, p2.requestID, p2.conversation, p2.text, p2.mode)
		case localapi.CommandGoalPause, localapi.CommandGoalResume, localapi.CommandGoalClear:
			receipt, err = client.GoalCommand(ctx, p2.requestID, p2.kind, p2.conversation, p2.goalID)
		case localapi.CommandConversationStop:
			receipt, err = client.Stop(ctx, p2.requestID, p2.conversation, p2.runID)
		case localapi.CommandModelSet:
			receipt, err = client.SetModel(ctx, p2.requestID, p2.conversation, p2.model.Provider, p2.model.Model, p2.model.Thinking)
		}
		return commandMsg{requestID: p2.requestID, receipt: receipt, err: err}
	}
}

func (m *Model) lookupCmd(requestID string) tea.Cmd {
	ctx, client := m.ctx, m.client
	return func() tea.Msg {
		receipt, err := client.Receipt(ctx, requestID)
		return commandMsg{requestID: requestID, lookup: true, receipt: receipt, err: err}
	}
}
