package tui

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/bubbles/textarea"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

type section int

const (
	secHome section = iota
	secConversations
	secWork
	secMemory
	secHealth
)

type pane int

const (
	paneList pane = iota
	paneDetail
	paneComposer
)

// Pending command states.
const (
	pendingSending  = "sending"
	pendingAccepted = "accepted"
	pendingUnknown  = "unknown"
)

// pending is a command the TUI sent and still reports on. A submit stays
// until an owner row identifies it by request or work ID.
type pending struct {
	requestID    string
	kind         string
	conversation string
	text         string
	mode         string
	runID        string
	goal         bool                    // input.submit: text is the goal
	goalID       string                  // goal.*: the goal it is for
	cwd          string                  // create only
	model        localapi.ModelSelection // create (optional) and model.set
	state        string
	receipt      localapi.Receipt
	note         string
	// lookupScheduled: the one early receipt lookup was already started.
	lookupScheduled bool
}

type workKind int

const (
	workHeader workKind = iota
	workAgent
	workJob
	workShell
)

type workItem struct {
	kind  workKind
	title string
	agent localapi.WorkAgent
	job   localapi.Job
	shell localapi.Shell
}

type memoryState struct {
	revision string // pinned revision; "" until the first listing
	latest   string // newer committed revision announced by an event
	dir      string
	path     string // selected file
	listing  *localapi.MemoryListing
	file     *localapi.MemoryFile
}

type prompt int

const (
	promptNone prompt = iota
	promptSearch
	promptName
	promptCWD
	promptModel        // pick a model from the catalog
	promptThinking     // pick one of the model's thinking levels
	promptThinkingText // levels unknown: type one
)

const (
	tickInterval   = time.Second
	reconcileEvery = 30 // ticks between bounded background refreshes
	tailEvery      = 2  // ticks between shell tail refreshes while it runs
	recentEvents   = 10
)

type tickMsg time.Time

type recentEvent struct {
	at    time.Time
	event localapi.Event
}

// Model is the whole TUI state. It is a Bubble Tea model; all I/O runs as
// commands so Update can be tested without a terminal.
type Model struct {
	ctx     context.Context
	client  Client
	home    string
	now     func() time.Time
	loc     *time.Location
	newID   func() string
	updates <-chan localclient.Update

	width, height int
	section       section
	focus         pane
	help          bool
	keyAliases    map[string]string
	confirmStop   bool
	stopTarget    stopTarget
	prompt        prompt
	form          *modelForm // the create or model form behind the model and thinking prompts
	pickCursor    int
	lastCWD       string // working directory of the last created conversation
	catalog       *localapi.ModelCatalog
	input         textinput.Model
	composer      textarea.Model
	status        string

	conn    string
	connErr string
	ticks   int

	inflight map[string]bool
	dirty    map[string]bool

	info     *localapi.Info
	roots    []localapi.Conversation
	children []localapi.Conversation
	cursor   [5]int
	filter   [5]string
	scroll   [5]int

	open string // conversation shown in Conversations
	// goal is the goal of the open conversation as last read; with
	// goalUnavailable it cannot be read now, and nil means unknown.
	goal            *localapi.Goal
	goalUnavailable bool
	// wantComposer: focus the composer when the opened conversation turns
	// out to be writable.
	wantComposer bool
	snap         *localapi.Snapshot
	older        []localapi.Row
	hasOlder     bool
	row          int
	follow       bool
	expanded     map[int64]bool

	work      []localapi.WorkTree
	shells    []localapi.Shell
	jobs      []localapi.Job
	workAt    time.Time
	tail      *localapi.ShellTail
	timings   *localapi.Timings
	runEvents *localapi.RunEvents
	mem       memoryState

	pending map[string]*pending
	held    []heldText
	order   []string
	recent  []recentEvent
}

// New returns the TUI model for client. The subscription starts in Init.
func New(ctx context.Context, client Client, home string) *Model {
	composer := textarea.New()
	composer.Placeholder = "Message the agent…"
	composer.ShowLineNumbers = false
	composer.Prompt = "│ "
	composer.CharLimit = 0
	composer.MaxHeight = 0
	composer.SetHeight(3)
	composer.KeyMap.InsertNewline = key.NewBinding(key.WithKeys("alt+enter", "ctrl+j"))
	composer.Cursor.SetMode(cursor.CursorStatic)
	input := textinput.New()
	input.Prompt = ""
	input.Cursor.SetMode(cursor.CursorStatic)
	return &Model{
		ctx:        ctx,
		client:     client,
		home:       home,
		keyAliases: loadKeyAliases(home),
		now:        time.Now,
		loc:        time.Local,
		newID:      newRequestID,
		width:      100,
		height:     30,
		section:    secConversations,
		composer:   composer,
		input:      input,
		conn:       labelConnecting,
		inflight:   map[string]bool{},
		dirty:      map[string]bool{},
		expanded:   map[int64]bool{},
		pending:    map[string]*pending{},
		follow:     true,
	}
}

func (m *Model) Init() tea.Cmd {
	m.updates = m.client.Subscribe(m.ctx, "")
	return tea.Batch(m.waitUpdate(), m.fetch(keyInfo), m.fetch(keyConvs), tick())
}

func tick() tea.Cmd {
	return tea.Tick(tickInterval, func(t time.Time) tea.Msg { return tickMsg(t) })
}

func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		return m, nil
	case tea.KeyMsg:
		cmd := m.key(msg)
		m.restoreHeld()
		return m, cmd
	case tickMsg:
		return m, m.onTick()
	case updateMsg:
		if !msg.open {
			return m, nil
		}
		return m, tea.Batch(m.onUpdate(msg.update), m.waitUpdate())
	case infoMsg:
		if msg.err == nil {
			m.info = &msg.info
			if m.mem.revision != "" && msg.info.MemoryRevision != "" && msg.info.MemoryRevision != m.mem.revision {
				m.mem.latest = msg.info.MemoryRevision
			}
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyInfo))
	case convsMsg:
		if msg.err == nil {
			m.roots, m.children = msg.roots, msg.children
			m.readGoal(append(slices.Clone(m.roots), m.children...)...)
			m.clampCursor(secConversations)
			if items := m.convItems(); m.open == "" && len(items) > 0 {
				return m, tea.Batch(m.done(keyConvs), m.openConversation(items[m.cursor[secConversations]].ID, false))
			}
			return m, tea.Batch(m.done(keyConvs), m.fetchIfVisible(secWork, keyWork))
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyConvs))
	case snapshotMsg:
		var focus tea.Cmd
		if msg.err == nil && msg.conversation == m.open {
			m.applySnapshot(msg.snapshot)
			focus = m.focusComposer()
			m.stopStillValid()
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keySnapshot), focus)
	case historyMsg:
		m.inflight["history"] = false
		if msg.err == nil && msg.conversation == m.open {
			m.older = append(slices.Clone(msg.page.Rows), m.older...)
			m.hasOlder = msg.page.HasMore
			m.row += len(msg.page.Rows)
		}
		return m, m.failed(msg.err)
	case workMsg:
		if msg.err == nil {
			m.work, m.shells, m.workAt = msg.trees, msg.shells, m.now()
			m.clampCursor(secWork)
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyWork), m.selectWork())
	case jobsMsg:
		if msg.err == nil {
			m.jobs = msg.jobs
			m.clampCursor(secWork)
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyJobs))
	case tailMsg:
		if shell, ok := m.selectedShell(); msg.err == nil && ok && shell.ID == msg.shellID {
			m.tail = &msg.tail
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyTail))
	case timingsMsg:
		if msg.err == nil && msg.conversation == m.healthConversation() {
			m.timings = &msg.timings
			m.clampCursor(secHealth)
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyTimings), m.fetch(keyEvents))
	case runEventsMsg:
		if msg.err == nil && msg.runID == m.selectedRun() {
			m.runEvents = &msg.events
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyEvents))
	case memTreeMsg:
		if msg.err == nil {
			m.mem.listing = &msg.listing
			if m.mem.revision == "" || m.mem.revision != msg.listing.Revision {
				m.mem.revision = msg.listing.Revision
			}
			if m.mem.latest == m.mem.revision {
				m.mem.latest = ""
			}
			m.clampCursor(secMemory)
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyMemTree))
	case memFileMsg:
		if msg.err == nil && msg.file.Path == m.mem.path {
			m.mem.file = &msg.file
			m.scroll[secMemory] = 0
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyMemFile))
	case modelsMsg:
		if msg.err == nil {
			m.catalog = &msg.catalog
			m.pointAtCurrentModel()
		}
		return m, tea.Batch(m.failed(msg.err), m.done(keyModels))
	case commandMsg:
		return m, m.onCommand(msg)
	}
	if m.focus == paneComposer {
		var cmd tea.Cmd
		m.composer, cmd = m.composer.Update(msg)
		return m, cmd
	}
	return m, nil
}

// failed shows a read error in the status line. Reads are retried by the
// next event, reconnect or background refresh.
func (m *Model) failed(err error) tea.Cmd {
	if err != nil && m.ctx.Err() == nil {
		m.status = "Read error: " + errorText(err)
	}
	return nil
}

func (m *Model) onTick() tea.Cmd {
	m.ticks++
	cmds := []tea.Cmd{tick()}
	if m.section == secWork && m.ticks%tailEvery == 0 {
		if shell, ok := m.selectedShell(); ok && shell.Running {
			cmds = append(cmds, m.fetch(keyTail))
		}
	}
	if m.ticks%reconcileEvery == 0 && m.conn == labelConnected {
		cmds = append(cmds, m.refreshAll()...)
		cmds = append(cmds, m.lookupUnknown()...)
	}
	return tea.Batch(cmds...)
}

func (m *Model) onUpdate(update localclient.Update) tea.Cmd {
	switch update.State {
	case localclient.StateConnected:
		m.conn, m.connErr = labelConnected, ""
		return tea.Batch(append(m.refreshAll(), m.lookupUnknown()...)...)
	case localclient.StateReconnecting:
		m.conn = labelReconnecting
		if update.Err != nil {
			m.connErr = errorText(update.Err)
		}
		return nil
	}
	event := update.Event
	if event == nil {
		return nil
	}
	m.recent = append(m.recent, recentEvent{m.now(), *event})
	if len(m.recent) > recentEvents {
		m.recent = m.recent[len(m.recent)-recentEvents:]
	}
	mine := event.ConversationID != "" && event.ConversationID == m.open
	var cmds []tea.Cmd
	switch event.Kind {
	case localapi.EventResync:
		return tea.Batch(m.refreshAll()...)
	case localapi.EventRunStarted, localapi.EventRunFinished:
		cmds = append(cmds, m.fetch(keyConvs))
		if mine {
			cmds = append(cmds, m.fetch(keySnapshot))
		}
		if event.ConversationID == m.healthConversation() {
			cmds = append(cmds, m.fetchIfVisible(secHealth, keyTimings))
		}
	case localapi.EventMessageAppended, localapi.EventToolStarted, localapi.EventToolFinished:
		if mine {
			cmds = append(cmds, m.fetch(keySnapshot))
		}
	case localapi.EventChildChanged:
		cmds = append(cmds, m.fetch(keyConvs), m.fetch(keyWork))
		if mine {
			cmds = append(cmds, m.fetch(keySnapshot))
		}
	case localapi.EventJobOccurred:
		cmds = append(cmds, m.fetch(keyJobs))
	case localapi.EventShellChanged:
		cmds = append(cmds, m.fetch(keyWork), m.fetchIfVisible(secWork, keyTail))
	case localapi.EventMemoryCommitted:
		var payload localapi.MemoryPayload
		if json.Unmarshal(event.Payload, &payload) == nil && payload.Revision != "" && payload.Revision != m.mem.revision {
			m.mem.latest = payload.Revision
		}
		cmds = append(cmds, m.fetch(keyInfo))
	case localapi.EventSnapshotInvalidate:
		var payload localapi.InvalidatePayload
		_ = json.Unmarshal(event.Payload, &payload)
		all := len(payload.Sections) == 0
		has := func(s string) bool { return all || slices.Contains(payload.Sections, s) }
		if mine && (has("snapshot") || has("model")) {
			cmds = append(cmds, m.fetch(keySnapshot))
		}
		if event.ConversationID == "" && has("model") { // home default changed
			cmds = append(cmds, m.fetch(keySnapshot), m.fetch(keyInfo))
		}
		if has("work") || has("shells") {
			cmds = append(cmds, m.fetch(keyWork))
		}
		if has("timings") && event.ConversationID == m.healthConversation() {
			cmds = append(cmds, m.fetchIfVisible(secHealth, keyTimings))
		}
		cmds = append(cmds, m.fetch(keyConvs))
	}
	return tea.Batch(cmds...)
}

// refreshAll refetches everything the TUI shows. Used after (re)connect and
// resync, and as a bounded background refresh.
func (m *Model) refreshAll() []tea.Cmd {
	cmds := []tea.Cmd{m.fetch(keyInfo), m.fetch(keyConvs), m.fetch(keyJobs), m.fetch(keyWork), m.fetch(keySnapshot)}
	switch m.section {
	case secHealth:
		cmds = append(cmds, m.fetch(keyTimings))
	case secMemory:
		cmds = append(cmds, m.fetch(keyMemTree))
	case secWork:
		cmds = append(cmds, m.fetch(keyTail))
	}
	return cmds
}

func (m *Model) fetchIfVisible(s section, key string) tea.Cmd {
	if m.section != s {
		return nil
	}
	return m.fetch(key)
}

func (m *Model) applySnapshot(s localapi.Snapshot) {
	atEnd := m.follow || m.row >= len(m.rows())-1
	m.snap = &s
	m.readGoal(s.Conversation)
	if len(s.Rows) == 0 || !s.HasMore {
		m.older, m.hasOlder = nil, false
	} else {
		first := s.Rows[0].ID
		kept := m.older[:0:0]
		for _, row := range m.older {
			if row.ID < first {
				kept = append(kept, row)
			}
		}
		m.older = kept
		if len(kept) == 0 {
			m.hasOlder = true
		}
	}
	rows := m.rows()
	if atEnd {
		m.row = max(0, len(rows)-1)
	} else {
		m.row = min(m.row, max(0, len(rows)-1))
	}
	m.order = slices.DeleteFunc(m.order, func(id string) bool {
		p := m.pending[id]
		if p.kind != localapi.CommandInputSubmit || p.conversation != m.open || p.state != pendingAccepted {
			return false
		}
		for _, row := range s.Rows {
			src := row.Source
			if row.Kind != localapi.RowUser || src == nil || src.Kind != "owner" {
				continue
			}
			if src.RequestID == id || (p.receipt.WorkID != "" && src.WorkID == p.receipt.WorkID) {
				delete(m.pending, id)
				return true
			}
		}
		return false
	})
}

func (m *Model) rows() []localapi.Row {
	if m.snap == nil {
		return m.older
	}
	if len(m.older) == 0 {
		return m.snap.Rows
	}
	return append(slices.Clone(m.older), m.snap.Rows...)
}

func (m *Model) drop(id string) {
	delete(m.pending, id)
	m.order = slices.DeleteFunc(m.order, func(s string) bool { return s == id })
}

func (m *Model) openConversation(id string, focusDetail bool) tea.Cmd {
	if id == "" {
		return nil
	}
	if id != m.open {
		m.open, m.snap, m.older, m.hasOlder = id, nil, nil, false
		m.goal, m.goalUnavailable = nil, false
		m.readGoal(append(slices.Clone(m.roots), m.children...)...)
		m.wantComposer = false
		m.row, m.follow = 0, true
		m.expanded = map[int64]bool{}
		m.timings, m.runEvents = nil, nil
		m.cursor[secHealth] = 0
	}
	if focusDetail {
		m.focus = paneDetail
		m.wantComposer = true
		if cmd := m.focusComposer(); cmd != nil {
			return tea.Batch(m.fetch(keySnapshot), cmd)
		}
	}
	return m.fetch(keySnapshot)
}

// focusComposer moves focus to the composer once the opened conversation is
// known to be writable.
func (m *Model) focusComposer() tea.Cmd {
	if !m.wantComposer || !m.writable() {
		return nil
	}
	m.wantComposer = false
	if m.section != secConversations || m.focus != paneDetail {
		return nil
	}
	m.focus = paneComposer
	return m.composer.Focus()
}

// openConv is the conversation header of the open conversation.
func (m *Model) openConv() (localapi.Conversation, bool) {
	if m.snap != nil && m.snap.Conversation.ID == m.open {
		return m.snap.Conversation, true
	}
	for _, c := range append(slices.Clone(m.roots), m.children...) {
		if c.ID == m.open {
			return c, true
		}
	}
	return localapi.Conversation{}, false
}

// readGoal takes the goal of the open conversation from the latest answer that
// has it. One that could not be read leaves the goal read before.
func (m *Model) readGoal(rows ...localapi.Conversation) {
	for _, c := range rows {
		if c.ID != m.open {
			continue
		}
		if m.goalUnavailable = c.GoalUnavailable; !c.GoalUnavailable {
			m.goal = c.Goal
		}
	}
}

func (m *Model) writable() bool {
	c, ok := m.openConv()
	return ok && c.Writable && m.can(localapi.CommandInputSubmit)
}

// can reports whether the daemon advertises capability. Before Info arrives
// nothing is advertised, so no control is offered.
func (m *Model) can(capability string) bool {
	return m.info != nil && slices.Contains(m.info.Capabilities, capability)
}

func (m *Model) activeRun() (string, bool) {
	if m.snap == nil || !m.snap.Conversation.Active || m.snap.Conversation.LastRun == nil {
		return "", false
	}
	return m.snap.Conversation.LastRun.ID, true
}

func (m *Model) healthConversation() string {
	if m.open != "" {
		return m.open
	}
	if len(m.roots) > 0 {
		return m.roots[0].ID
	}
	return ""
}

func (m *Model) selectedRun() string {
	if m.timings == nil || len(m.timings.Runs) == 0 {
		return ""
	}
	return m.timings.Runs[min(m.cursor[secHealth], len(m.timings.Runs)-1)].RunID
}

// workRoots are the root conversations whose trees and shells Work shows:
// the open conversation, every running root, and the roots of known children.
func (m *Model) workRoots() []string {
	parents := map[string]string{}
	for _, c := range m.children {
		parents[c.ID] = c.ParentID
	}
	var roots []string
	add := func(id string) {
		for depth := 0; parents[id] != "" && depth < 64; depth++ {
			id = parents[id]
		}
		if id != "" && !slices.Contains(roots, id) && len(roots) < maxWorkRoots {
			roots = append(roots, id)
		}
	}
	if m.open != "" {
		add(m.open)
	}
	for _, c := range m.roots {
		if c.Active {
			add(c.ID)
		}
	}
	for _, c := range m.children {
		add(c.ID)
	}
	return roots
}

func (m *Model) title(id string) string {
	for _, c := range append(slices.Clone(m.roots), m.children...) {
		if c.ID == id {
			return c.Title
		}
	}
	return shortID(id)
}

func (m *Model) convItems() []localapi.Conversation {
	query := strings.ToLower(m.filter[secConversations])
	var local, slack []localapi.Conversation
	for _, c := range m.roots {
		if query != "" && !strings.Contains(strings.ToLower(c.Title+" "+c.ID), query) {
			continue
		}
		if c.Origin == localapi.OriginLocal {
			local = append(local, c)
		} else {
			slack = append(slack, c)
		}
	}
	return append(local, slack...)
}

func (m *Model) workItems() []workItem {
	query := strings.ToLower(m.filter[secWork])
	match := func(s string) bool { return query == "" || strings.Contains(strings.ToLower(s), query) }
	var items []workItem
	for _, tree := range m.work {
		items = append(items, workItem{kind: workHeader, title: "Subagents · " + m.title(tree.RootID)})
		for _, agent := range tree.Agents {
			if match(agent.Name + " " + agent.ID + " " + agent.Status) {
				items = append(items, workItem{kind: workAgent, agent: agent})
			}
		}
	}
	if len(m.jobs) > 0 {
		items = append(items, workItem{kind: workHeader, title: "Jobs"})
		for _, job := range m.jobs {
			if match(job.Name + " " + job.Kind) {
				items = append(items, workItem{kind: workJob, job: job})
			}
		}
	}
	if len(m.shells) > 0 {
		items = append(items, workItem{kind: workHeader, title: "Shells"})
		for _, shell := range m.shells {
			if match(shell.Command + " " + shell.ID) {
				items = append(items, workItem{kind: workShell, shell: shell})
			}
		}
	}
	return items
}

func (m *Model) memItems() []localapi.MemoryEntry {
	var items []localapi.MemoryEntry
	if m.mem.dir != "" {
		items = append(items, localapi.MemoryEntry{Path: parentDir(m.mem.dir), Directory: true, Description: ".."})
	}
	if m.mem.listing == nil {
		return items
	}
	query := strings.ToLower(m.filter[secMemory])
	for _, entry := range m.mem.listing.Entries {
		if query == "" || strings.Contains(strings.ToLower(entry.Path+" "+entry.Description), query) {
			items = append(items, entry)
		}
	}
	return items
}

func parentDir(dir string) string {
	dir = strings.TrimSuffix(dir, "/")
	if i := strings.LastIndex(dir, "/"); i >= 0 {
		return dir[:i+1]
	}
	return ""
}

func (m *Model) listLen(s section) int {
	switch s {
	case secConversations:
		return len(m.convItems())
	case secWork:
		return len(m.workItems())
	case secMemory:
		return len(m.memItems())
	case secHealth:
		if m.timings != nil {
			return len(m.timings.Runs)
		}
	}
	return 0
}

func (m *Model) clampCursor(s section) {
	m.cursor[s] = max(0, min(m.cursor[s], m.listLen(s)-1))
	if s == secWork {
		items := m.workItems()
		for m.cursor[s] < len(items)-1 && items[m.cursor[s]].kind == workHeader {
			m.cursor[s]++
		}
	}
}

func (m *Model) selectedWork() (workItem, bool) {
	items := m.workItems()
	if len(items) == 0 {
		return workItem{}, false
	}
	return items[min(m.cursor[secWork], len(items)-1)], true
}

func (m *Model) selectedShell() (localapi.Shell, bool) {
	item, ok := m.selectedWork()
	return item.shell, ok && item.kind == workShell
}

// selectWork loads the shell tail for a newly selected shell.
func (m *Model) selectWork() tea.Cmd {
	shell, ok := m.selectedShell()
	if !ok {
		m.tail = nil
		return nil
	}
	if m.tail != nil && m.tail.Shell.ID != shell.ID {
		m.tail = nil
	}
	if m.tail == nil {
		return m.fetch(keyTail)
	}
	return nil
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
