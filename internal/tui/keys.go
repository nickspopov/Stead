package tui

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// loadKeyAliases reads "tui.keyAliases" (key -> command key) from the home's
// config.json, so commands work on a non-Latin keyboard layout. No file, no aliases.
func loadKeyAliases(home string) map[string]string {
	var c struct {
		TUI struct {
			KeyAliases map[string]string `json:"keyAliases"`
		} `json:"tui"`
	}
	if data, err := os.ReadFile(filepath.Join(home, "config.json")); err == nil {
		_ = json.Unmarshal(data, &c)
	}
	return c.TUI.KeyAliases
}

func (m *Model) commandKey(msg tea.KeyMsg) string {
	k := msg.String()
	if alias, ok := m.keyAliases[k]; ok && !msg.Paste {
		return alias
	}
	return k
}

func (m *Model) key(msg tea.KeyMsg) tea.Cmd {
	if msg.String() == "ctrl+c" {
		return tea.Quit
	}
	if m.help {
		m.help = false
		return nil
	}
	if m.confirmStop {
		return m.confirmKey(m.commandKey(msg))
	}
	if m.prompt != promptNone {
		return m.promptKey(msg)
	}
	if m.focus == paneComposer {
		return m.composerKey(msg)
	}
	k := m.commandKey(msg)
	switch k {
	case "q":
		return tea.Quit
	case "?":
		m.help = true
		return nil
	case "1", "2", "3", "4", "5":
		return m.switchSection(section(k[0] - '1'))
	case "tab":
		return m.cycleFocus(1)
	case "shift+tab":
		return m.cycleFocus(-1)
	case "/":
		if m.section != secHome {
			m.prompt = promptSearch
			m.input.Placeholder = "search"
			m.input.SetValue(m.filter[m.section])
			m.focus = paneList
			return m.input.Focus()
		}
	case "esc":
		m.status = ""
		if m.filter[m.section] != "" {
			m.filter[m.section] = ""
			m.clampCursor(m.section)
		}
		return nil
	case "n":
		return m.startCreate()
	case "m":
		return m.startModelEdit()
	case "x":
		return m.askStop()
	case "r":
		if m.section == secMemory {
			m.mem.revision, m.mem.latest = "", ""
			return tea.Batch(m.fetch(keyMemTree), m.fetch(keyMemFile))
		}
		return tea.Batch(m.refreshAll()...)
	}
	if m.focus == paneDetail {
		return m.detailKey(k)
	}
	return m.listKey(k)
}

func (m *Model) switchSection(s section) tea.Cmd {
	m.section = s
	m.focus = paneList
	m.composer.Blur()
	if s == secHome {
		m.focus = paneDetail
	}
	switch s {
	case secWork:
		return tea.Batch(m.fetch(keyWork), m.fetch(keyJobs), m.selectWork())
	case secMemory:
		if m.mem.listing == nil {
			return m.fetch(keyMemTree)
		}
	case secHealth:
		return m.fetch(keyTimings)
	}
	return nil
}

func (m *Model) panes() []pane {
	switch {
	case m.section == secHome:
		return []pane{paneDetail}
	case m.section == secConversations && m.writable():
		return []pane{paneList, paneDetail, paneComposer}
	}
	return []pane{paneList, paneDetail}
}

func (m *Model) cycleFocus(step int) tea.Cmd {
	panes := m.panes()
	i := 0
	for j, p := range panes {
		if p == m.focus {
			i = j
		}
	}
	m.focus = panes[(i+step+len(panes))%len(panes)]
	if m.focus == paneComposer {
		return m.composer.Focus()
	}
	m.composer.Blur()
	return nil
}

func (m *Model) listKey(k string) tea.Cmd {
	s := m.section
	n := m.listLen(s)
	move := func(delta int) tea.Cmd {
		m.cursor[s] = max(0, min(m.cursor[s]+delta, n-1))
		if s == secWork {
			items := m.workItems()
			for m.cursor[s] > 0 && m.cursor[s] < len(items) && items[m.cursor[s]].kind == workHeader {
				if delta < 0 {
					m.cursor[s]--
				} else if m.cursor[s] < len(items)-1 {
					m.cursor[s]++
				} else {
					break
				}
			}
		}
		return m.onSelect(false)
	}
	switch k {
	case "j", "down":
		return move(1)
	case "k", "up":
		return move(-1)
	case "pgdown":
		return move(m.bodyHeight() / 2)
	case "pgup":
		return move(-m.bodyHeight() / 2)
	case "g", "home":
		return move(-n)
	case "G", "end":
		return move(n)
	case "enter", "l", "right":
		return m.onSelect(true)
	case "h", "left", "backspace":
		if s == secMemory && m.mem.dir != "" {
			m.mem.dir = parentDir(m.mem.dir)
			m.cursor[s] = 0
			return m.fetch(keyMemTree)
		}
	}
	return nil
}

// onSelect reacts to the list cursor; enter also opens the item.
func (m *Model) onSelect(enter bool) tea.Cmd {
	switch m.section {
	case secConversations:
		items := m.convItems()
		if len(items) == 0 {
			return nil
		}
		return m.openConversation(items[m.cursor[secConversations]].ID, enter)
	case secWork:
		item, ok := m.selectedWork()
		if !ok {
			return nil
		}
		if enter && item.kind == workAgent {
			m.section = secConversations
			return m.openConversation(item.agent.ID, true)
		}
		if enter {
			m.focus = paneDetail
		}
		return m.selectWork()
	case secMemory:
		items := m.memItems()
		if len(items) == 0 {
			return nil
		}
		entry := items[m.cursor[secMemory]]
		if entry.Directory {
			if !enter {
				return nil
			}
			m.mem.dir, m.mem.path, m.mem.file = entry.Path, "", nil
			m.cursor[secMemory] = 0
			m.filter[secMemory] = ""
			return m.fetch(keyMemTree)
		}
		if entry.Path != m.mem.path {
			m.mem.path, m.mem.file = entry.Path, nil
		}
		if enter {
			m.focus = paneDetail
		}
		return m.fetch(keyMemFile)
	case secHealth:
		m.runEvents = nil
		if enter {
			m.focus = paneDetail
		}
		return m.fetch(keyEvents)
	}
	return nil
}

func (m *Model) detailKey(k string) tea.Cmd {
	s := m.section
	page := max(1, m.bodyHeight()/2)
	if s == secConversations {
		rows := m.rows()
		switch k {
		case "j", "down":
			m.row = min(m.row+1, max(0, len(rows)-1))
			m.follow = m.row == len(rows)-1
			m.scroll[s] = -1
		case "k", "up":
			m.row = max(0, m.row-1)
			m.follow = false
			m.scroll[s] = -1
		case "g", "home":
			m.row, m.follow, m.scroll[s] = 0, false, -1
		case "G", "end":
			m.row, m.follow, m.scroll[s] = max(0, len(rows)-1), true, -1
		case "enter", " ":
			if m.row < len(rows) && rows[m.row].Kind == localapi.RowStep {
				id := rows[m.row].ID
				m.expanded[id] = !m.expanded[id]
				m.scroll[s] = -1
			}
		case "e":
			open := !m.allExpanded()
			for _, row := range rows {
				if row.Kind == localapi.RowStep {
					m.expanded[row.ID] = open
				}
			}
			m.scroll[s] = -1
		case "[":
			return m.loadOlder()
		case "pgdown":
			m.follow = false
			m.scroll[s] = m.transcriptOffset() + page
		case "pgup":
			m.follow = false
			m.scroll[s] = max(0, m.transcriptOffset()-page)
		}
		return nil
	}
	switch k {
	case "j", "down":
		m.scroll[s]++
	case "k", "up":
		m.scroll[s] = max(0, m.scroll[s]-1)
	case "pgdown":
		m.scroll[s] += page
	case "pgup":
		m.scroll[s] = max(0, m.scroll[s]-page)
	case "g", "home":
		m.scroll[s] = 0
	case "h", "left", "esc":
		m.focus = paneList
	}
	return nil
}

func (m *Model) allExpanded() bool {
	for _, row := range m.rows() {
		if row.Kind == localapi.RowStep && !m.expanded[row.ID] {
			return false
		}
	}
	return true
}

func (m *Model) loadOlder() tea.Cmd {
	rows := m.rows()
	if m.open == "" || len(rows) == 0 || !(m.hasOlder || (m.snap != nil && m.snap.HasMore && len(m.older) == 0)) || m.inflight["history"] {
		return nil
	}
	m.inflight["history"] = true
	ctx, client, id, before := m.ctx, m.client, m.open, rows[0].ID
	return func() tea.Msg {
		page, err := client.History(ctx, id, before, snapshotLimit)
		return historyMsg{id, page, err}
	}
}

func (m *Model) promptKey(msg tea.KeyMsg) tea.Cmd {
	if m.form != nil {
		return m.formKey(msg)
	}
	switch msg.String() {
	case "esc":
		m.filter[m.section] = ""
		m.clampCursor(m.section)
		fallthrough
	case "enter":
		m.prompt = promptNone
		m.input.Blur()
		return nil
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	m.filter[m.section] = m.input.Value()
	m.cursor[m.section] = 0
	m.clampCursor(m.section)
	return cmd
}

func (m *Model) composerKey(msg tea.KeyMsg) tea.Cmd {
	switch msg.String() {
	case "tab":
		return m.cycleFocus(1)
	case "shift+tab":
		return m.cycleFocus(-1)
	case "esc":
		m.composer.Blur()
		m.focus = paneDetail
		return nil
	case "enter":
		// Local input never steers a Slack conversation's run; the daemon queues it.
		if _, running := m.activeRun(); running {
			if c, _ := m.openConv(); c.Origin != localapi.OriginSlack {
				return m.submit(localapi.ModeSteer)
			}
		}
		return m.submit(localapi.ModeFollowUp)
	case "ctrl+f":
		return m.submit(localapi.ModeFollowUp)
	case "ctrl+x":
		return m.askStop()
	}
	var cmd tea.Cmd
	m.composer, cmd = m.composer.Update(msg)
	return cmd
}

func (m *Model) submit(mode string) tea.Cmd {
	text := m.composer.Value()
	if strings.TrimSpace(text) == "" || !m.writable() {
		return nil
	}
	if m.info != nil && m.info.Limits.MaxInputBytes > 0 && len(text) > m.info.Limits.MaxInputBytes {
		m.status = "Message is too large for the daemon; shorten it."
		return nil
	}
	if goal, word, ok := localclient.ParseGoal(text); ok {
		return m.goalCommand(goal, word, mode)
	}
	m.composer.Reset()
	m.follow = true
	return m.send(&pending{kind: localapi.CommandInputSubmit, conversation: m.open, text: text, mode: mode})
}

// goalCommand is "/goal" in the input. It answers in the status line and is
// never sent as a message; a goal that is refused stays in the input.
func (m *Model) goalCommand(goal string, word localclient.GoalWord, mode string) tea.Cmd {
	unfinished := m.goal != nil && m.goal.State != localapi.GoalReached
	// Of a goal that cannot be read now, the last one read is shown and can be cleared.
	known := goal == "" && (word == localclient.GoalShow && m.goal != nil || word == localclient.GoalClear && unfinished)
	switch {
	case !m.can("goal"):
		m.status = "This daemon cannot set goals; nothing was sent."
	case m.goalUnavailable && !known:
		m.status = "The goal of this conversation cannot be read now; nothing was sent."
		return m.fetch(keyConvs)
	case goal != "" && unfinished:
		m.status = "There is a goal that is not reached; /goal clear first. Nothing was sent. " + line(localclient.DescribeGoal(m.goal), 200)
	case goal != "":
		m.composer.Reset()
		m.follow = true
		return m.send(&pending{kind: localapi.CommandInputSubmit, conversation: m.open, text: goal, mode: mode, goal: true})
	case word == localclient.GoalShow:
		m.composer.Reset()
		m.status = line(localclient.DescribeGoal(m.goal), 400)
		if m.goalUnavailable {
			m.status = "Cannot be read now; as last read: " + m.status
		}
	case !unfinished:
		m.composer.Reset()
		m.status = "There is no goal to " + string(word) + " here."
	default:
		m.composer.Reset()
		return m.send(&pending{kind: word.Command(), conversation: m.open, goalID: m.goal.ID})
	}
	return nil
}

func (m *Model) askStop() tea.Cmd {
	c, ok := m.openConv()
	run, running := m.activeRun()
	switch {
	case m.section != secConversations || !ok:
		m.status = "Open a conversation to stop it."
	case c.Origin == localapi.OriginChild:
		m.status = "Subagents cannot be stopped from here (in this version)."
	case !m.can(localapi.CommandConversationStop):
		m.status = "The daemon does not support stopping."
	case !running:
		m.status = "Nothing is running in this conversation."
	default:
		m.confirmStop = true
		m.stopTarget = stopTarget{conversation: m.open, runID: run, requestID: m.newID()}
	}
	return nil
}

// stopTarget is the run the open stop confirmation was shown for.
type stopTarget struct {
	conversation, runID, requestID string
}

// stopStillValid closes the confirmation when the run it was shown for is
// no longer the running run of the open conversation.
func (m *Model) stopStillValid() bool {
	if !m.confirmStop {
		return false
	}
	run, running := m.activeRun()
	if m.open == m.stopTarget.conversation && running && run == m.stopTarget.runID {
		return true
	}
	m.confirmStop = false
	m.status = "Run changed; stop cancelled."
	return false
}

func (m *Model) confirmKey(k string) tea.Cmd {
	if !m.stopStillValid() {
		return nil
	}
	m.confirmStop = false
	if k != "y" && k != "enter" {
		m.status = "Stop cancelled."
		return nil
	}
	target := m.stopTarget
	run := target.runID
	if c, _ := m.openConv(); c.Origin == localapi.OriginSlack {
		run = "" // the daemon cannot fence a Slack stop to one run
	}
	return m.send(&pending{requestID: target.requestID, kind: localapi.CommandConversationStop, conversation: target.conversation, runID: run})
}

// send records a command and sends it, with a fresh request ID unless the
// caller fixed one. Retries of an unknown outcome reuse the ID.
func (m *Model) send(p *pending) tea.Cmd {
	if p.requestID == "" {
		p.requestID = m.newID()
	}
	p.state = pendingSending
	m.pending[p.requestID] = p
	m.order = append(m.order, p.requestID)
	return m.submitCmd(p)
}
