package tui

import (
	"fmt"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/nickspopov/stead/internal/localapi"
)

var (
	styleSelected = lipgloss.NewStyle().Reverse(true)
	styleBold     = lipgloss.NewStyle().Bold(true)
	styleFaint    = lipgloss.NewStyle().Faint(true)
	styleWarn     = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3"))
	styleError    = lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
)

const minWidth, minHeight = 40, 10

// listLine is one rendered list line; item is the list index or -1.
type listLine struct {
	text string
	item int
}

func (m *Model) View() string {
	if m.width < minWidth || m.height < minHeight {
		return "Window too small for stead tui."
	}
	lines := []string{m.headerLine(), m.tabsLine()}
	body := m.body()
	if m.help {
		body = m.overlay(body, helpLines)
	}
	if m.confirmStop {
		body = m.overlay(body, []string{labelStopScope, labelStopKeeps, "", "y: stop · any other key: cancel"})
	}
	if m.prompt == promptModel || m.prompt == promptThinking {
		body = m.overlay(body, m.pickerLines(m.bodyHeight()-4))
	}
	lines = append(lines, body...)
	lines = append(lines, m.footerLine())
	return strings.Join(lines, "\n")
}

func (m *Model) bodyHeight() int { return m.height - 3 }

func (m *Model) listWidth() int { return max(24, min(44, m.width/3)) }

func (m *Model) detailWidth() int {
	if m.section == secHome {
		return m.width
	}
	return m.width - m.listWidth() - 1
}

func (m *Model) headerLine() string {
	parts := []string{"Stead"}
	if m.info != nil {
		parts[0] = m.info.Product
		state := m.info.State
		if m.conn != labelConnected {
			state = "disconnected"
		}
		parts = append(parts, "service: "+state, modelText(m.info.DefaultModel))
		if m.info.MemoryRevision != "" {
			parts = append(parts, "memory "+shortID(m.info.MemoryRevision))
		}
	}
	parts = append(parts, m.home)
	left := line(strings.Join(parts, " · "), m.width)
	conn := "● " + m.conn
	if m.conn != labelConnected {
		conn = "⟳ " + m.conn
	}
	conn = cut(conn, m.width/2)
	room := m.width - ansi.StringWidth(conn) - 1
	header := pad(cut(left, room), room) + " " + conn
	if m.conn != labelConnected {
		return styleWarn.Render(header)
	}
	return styleBold.Render(header)
}

func (m *Model) tabsLine() string {
	var b strings.Builder
	for i, label := range sectionLabels {
		tab := fmt.Sprintf(" %d %s ", i+1, label)
		if section(i) == m.section {
			tab = styleSelected.Render(tab)
		}
		b.WriteString(tab)
	}
	return pad(b.String(), m.width)
}

func (m *Model) footerLine() string {
	switch m.prompt {
	case promptSearch:
		return pad("Search: "+m.input.View(), m.width)
	case promptName:
		return pad("New conversation: "+m.input.View()+"  (Enter next, Esc cancel)", m.width)
	case promptCWD:
		return pad("Working directory: "+m.input.View()+"  (Enter next, Esc cancel)", m.width)
	case promptModel, promptThinking:
		return pad("Filter: "+m.input.View()+"  (↑/↓ move, Enter choose, Esc cancel)", m.width)
	case promptThinkingText:
		return pad("Thinking: "+m.input.View()+"  (Enter save, Esc cancel)", m.width)
	}
	if m.status != "" {
		return pad(line(m.status, m.width), m.width)
	}
	var hint string
	switch {
	case m.focus == paneComposer:
		send := "Enter send"
		if _, running := m.activeRun(); running {
			send = "Enter steer run · Ctrl+F queue"
		}
		hint = send + " · Alt+Enter newline · Ctrl+X stop · Esc leave"
	case m.section == secConversations && m.focus == paneDetail:
		hint = "Enter step · e all steps · [ earlier · x stop · m model · Tab input · ? help"
	case m.section == secHome:
		hint = "1–5 sections · r refresh · ? help · q quit"
	default:
		hint = "Tab panes · Enter open · / search · n new · ? help · q quit"
	}
	return styleFaint.Render(pad(hint, m.width))
}

func (m *Model) overlay(body []string, text []string) []string {
	width := min(m.width-4, 76)
	var box []string
	box = append(box, "┌"+strings.Repeat("─", width)+"┐")
	for _, t := range text {
		for _, l := range wrap(t, width-2) {
			box = append(box, "│ "+pad(l, width-2)+" │")
		}
	}
	box = append(box, "└"+strings.Repeat("─", width)+"┘")
	out := append([]string(nil), body...)
	top := max(0, (len(out)-len(box))/2)
	for i, l := range box {
		if top+i < len(out) {
			out[top+i] = pad("  "+l, m.width)
		}
	}
	return out
}

func (m *Model) body() []string {
	h := m.bodyHeight()
	if m.section == secHome {
		return fit(m.homeLines(), h, m.width, m.scroll[secHome])
	}
	lw, dw := m.listWidth(), m.detailWidth()
	left := m.renderList(m.listLines(lw), lw, h)
	right := m.detailLines(dw, h)
	sep := "│"
	if m.focus != paneList {
		sep = styleFaint.Render("│")
	}
	out := make([]string, h)
	for i := range out {
		out[i] = pad(left[i], lw) + sep + pad(right[i], dw)
	}
	return out
}

// fit returns exactly h lines of width w starting at offset.
func fit(lines []string, h, w, offset int) []string {
	offset = max(0, min(offset, len(lines)-h))
	out := make([]string, h)
	for i := range out {
		if offset+i < len(lines) {
			out[i] = pad(lines[offset+i], w)
		} else {
			out[i] = strings.Repeat(" ", w)
		}
	}
	return out
}

func (m *Model) renderList(lines []listLine, w, h int) []string {
	cursor := m.cursor[m.section]
	at := 0
	for i, l := range lines {
		if l.item == cursor {
			at = i
		}
	}
	offset := max(0, at-h+1)
	if at < h {
		offset = 0
	}
	out := make([]string, h)
	for i := range out {
		j := offset + i
		if j >= len(lines) {
			out[i] = strings.Repeat(" ", w)
			continue
		}
		text := pad(lines[j].text, w)
		if lines[j].item >= 0 && lines[j].item == cursor {
			if m.focus == paneList {
				text = styleSelected.Render(text)
			} else {
				text = styleBold.Render(text)
			}
		}
		out[i] = text
	}
	return out
}

func (m *Model) listTitle(title string, w int) listLine {
	if f := m.filter[m.section]; f != "" {
		title += " · search: " + f
	}
	return listLine{styleBold.Render(line(title, w)), -1}
}

func (m *Model) listLines(w int) []listLine {
	switch m.section {
	case secConversations:
		lines := []listLine{m.listTitle(labelConversations, w)}
		group := ""
		for i, c := range m.convItems() {
			g := "Local"
			if c.Origin != localapi.OriginLocal {
				g = "Slack"
			}
			if g != group {
				group = g
				lines = append(lines, listLine{styleFaint.Render(g), -1})
			}
			marker := " "
			if c.ID == m.open {
				marker = "›"
			}
			lines = append(lines, listLine{marker + runGlyph(c.LastRun) + " " + line(c.Title, w-3), i})
		}
		if len(m.roots) == 0 {
			lines = append(lines, listLine{styleFaint.Render("no conversations yet · n for new"), -1})
		}
		return lines
	case secWork:
		lines := []listLine{m.listTitle(labelWork, w)}
		for i, item := range m.workItems() {
			switch item.kind {
			case workHeader:
				lines = append(lines, listLine{styleFaint.Render(line(item.title, w)), -1})
			case workAgent:
				a := item.agent
				indent := strings.Repeat("  ", max(0, a.Depth-1))
				lines = append(lines, listLine{" " + indent + agentGlyph(a.Status) + " " + line(a.Name, w/2) + " " + styleFaint.Render(fmtDur(m.agentElapsed(a))), i})
			case workJob:
				j := item.job
				lines = append(lines, listLine{" " + jobGlyph(j) + " " + line(j.Name, w-4), i})
			case workShell:
				s := item.shell
				glyph := "○"
				if s.Running {
					glyph = "●"
				} else if s.ExitCode != nil && *s.ExitCode != 0 {
					glyph = "✗"
				}
				lines = append(lines, listLine{" " + glyph + " " + line(s.Command, w-4), i})
			}
		}
		if len(lines) == 1 {
			lines = append(lines, listLine{styleFaint.Render("no subagents, jobs or shells"), -1})
		}
		return lines
	case secMemory:
		title := labelMemory + " /" + m.mem.dir
		lines := []listLine{m.listTitle(title, w)}
		for i, e := range m.memItems() {
			name := strings.TrimPrefix(e.Path, m.mem.dir)
			if e.Description == ".." && e.Directory {
				name = ".."
			}
			glyph := " "
			if e.Directory {
				glyph = "▸"
			}
			lines = append(lines, listLine{glyph + " " + line(name, w-2), i})
		}
		return lines
	case secHealth:
		lines := []listLine{m.listTitle(labelHealth+" · "+m.title(m.healthConversation()), w)}
		if m.timings == nil {
			return append(lines, listLine{styleFaint.Render("loading…"), -1})
		}
		for i, r := range m.timings.Runs {
			text := fmt.Sprintf("%s %-11s %7s", m.clock(r.StartedNS), statusLabel(r.Status), fmtDur(m.wall(r)))
			if r.Failed > 0 {
				text += fmt.Sprintf(" ✗%d", r.Failed)
			}
			lines = append(lines, listLine{" " + text, i})
		}
		if len(m.timings.Runs) == 0 {
			lines = append(lines, listLine{styleFaint.Render("no runs"), -1})
		}
		return lines
	}
	return nil
}

func (m *Model) detailLines(w, h int) []string {
	switch m.section {
	case secConversations:
		return m.conversationDetail(w, h)
	case secWork:
		return fit(m.workDetail(w), h, w, m.scroll[secWork])
	case secMemory:
		return fit(m.memoryDetail(w), h, w, m.scroll[secMemory])
	case secHealth:
		return fit(m.healthDetail(w), h, w, m.scroll[secHealth])
	}
	return fit(nil, h, w, 0)
}

// Conversation detail

func (m *Model) composerHeight() int {
	if m.writable() {
		return m.composer.Height() + 1
	}
	return 1
}

func (m *Model) transcriptHeight() int { return m.bodyHeight() - 1 - m.composerHeight() }

func (m *Model) conversationDetail(w, h int) []string {
	c, ok := m.openConv()
	if !ok {
		return fit([]string{styleFaint.Render("Select a conversation on the left.")}, h, w, 0)
	}
	head := []string{c.Title, originLabel(c.Origin), modelText(c.Model)}
	if c.LastRun != nil {
		head = append(head, "run "+statusLabel(c.LastRun.Status)+m.since(c.LastRun))
	}
	if m.snap != nil && m.snap.Queue.Pending+m.snap.Queue.SteerPending > 0 {
		head = append(head, fmt.Sprintf("queued %d", m.snap.Queue.Pending+m.snap.Queue.SteerPending))
	}
	out := []string{styleBold.Render(line(strings.Join(head, " · "), w))}
	lines, start, end := m.transcriptLines(w)
	th := m.transcriptHeight()
	out = append(out, fit(lines, th, w, m.offsetFor(len(lines), start, end, th))...)
	switch {
	case m.writable():
		m.composer.SetWidth(w)
		label := styleFaint.Render("Input (Tab)")
		if m.focus == paneComposer {
			label = styleBold.Render("Input")
		}
		if c.Origin == localapi.OriginSlack {
			label += styleFaint.Render(" · " + labelSlackLocal)
		}
		out = append(out, pad(label, w))
		out = append(out, strings.Split(m.composer.View(), "\n")...)
	case c.Origin == localapi.OriginChild:
		out = append(out, styleWarn.Render(pad(labelChildReadOnly, w)))
	default:
		out = append(out, styleWarn.Render(pad("Read-only: the daemon does not accept input.", w)))
	}
	return fit(out, h, w, 0)
}

func (m *Model) offsetFor(total, start, end, h int) int {
	if s := m.scroll[secConversations]; s >= 0 {
		return max(0, min(s, total-h))
	}
	if m.follow {
		return max(0, total-h)
	}
	return max(0, min(start, end-h))
}

func (m *Model) transcriptOffset() int {
	lines, start, end := m.transcriptLines(m.detailWidth())
	return m.offsetFor(len(lines), start, end, m.transcriptHeight())
}

// transcriptLines renders the transcript and returns the line range of the
// selected row.
func (m *Model) transcriptLines(w int) (lines []string, start, end int) {
	rows := m.rows()
	if m.snap == nil {
		return []string{styleFaint.Render("loading…")}, 0, 1
	}
	if m.hasOlder || (m.snap.HasMore && len(m.older) == 0) {
		lines = append(lines, styleFaint.Render("… earlier messages available: [ to load"))
	}
	for i, row := range rows {
		block := m.rowLines(row, w-2)
		gutter := "  "
		if i == m.row {
			start = len(lines)
			gutter = "▌ "
			if m.focus != paneDetail {
				gutter = "│ "
			}
		}
		for _, l := range block {
			lines = append(lines, gutter+l)
		}
		if i == m.row {
			end = len(lines)
		}
		lines = append(lines, "")
	}
	for _, id := range m.order {
		p := m.pending[id]
		if p.kind != localapi.CommandInputSubmit || p.conversation != m.open {
			continue
		}
		lines = append(lines, "  "+styleFaint.Render(line(pendingText(p), w-2)))
	}
	if len(rows) == 0 && len(lines) == 0 {
		lines = append(lines, styleFaint.Render("no messages yet"))
	}
	return lines, start, end
}

func pendingText(p *pending) string {
	text := strings.Join(strings.Fields(p.text), " ")
	if p.goal {
		text = "goal: " + text
	}
	switch p.state {
	case pendingSending:
		return "⧗ sending: " + text
	case pendingUnknown:
		return "⧗ awaiting confirmation (checking by request_id): " + text
	}
	status := ""
	if p.receipt.WorkStatus != "" {
		status = " [" + p.receipt.WorkStatus + "]"
	}
	if p.note != "" {
		status += " (" + p.note + ")"
	}
	if p.mode == localapi.ModeSteer {
		return "✓ accepted" + status + ", will be read at the next safe point: " + text
	}
	return "✓ queued" + status + ": " + text
}

func (m *Model) rowLines(row localapi.Row, w int) []string {
	switch row.Kind {
	case localapi.RowUser, localapi.RowAssistant:
		who := "You"
		if row.Kind == localapi.RowAssistant {
			who = "Agent"
		}
		out := []string{styleBold.Render(who)}
		if row.Text != nil {
			out = append(out, wrap(row.Text.Text, w)...)
			out = append(out, truncNote(row.Text)...)
		}
		return out
	case localapi.RowStep:
		if row.Step == nil {
			return nil
		}
		return m.stepLines(row, w)
	}
	return []string{styleFaint.Render(row.Kind)}
}

func (m *Model) stepLines(row localapi.Row, w int) []string {
	s := row.Step
	open := m.expanded[row.ID]
	arrow := "▸"
	if open {
		arrow = "▾"
	}
	head := arrow + " " + s.ToolName + " " + stepGlyph(s.Status)
	if s.DurationMS != nil {
		head += " " + fmtDur(*s.DurationMS*int64(time.Millisecond))
	}
	code := strings.Split(clean(s.Code.Text), "\n")
	if !open {
		summary := head + "  " + strings.TrimSpace(code[0])
		if len(code) > 1 {
			summary += fmt.Sprintf("  (+%d lines)", len(code)-1)
		}
		if s.Error != nil {
			summary += "  error"
		}
		return []string{line(summary, w)}
	}
	out := []string{line(head, w)}
	for _, l := range wrap(s.Code.Text, w-2) {
		out = append(out, styleFaint.Render("│ ")+l)
	}
	out = append(out, truncNote(&s.Code)...)
	section := func(title string, text *localapi.BoundedText, style lipgloss.Style) {
		if text == nil {
			return
		}
		out = append(out, style.Render(title))
		for _, l := range wrap(text.Text, w-2) {
			out = append(out, "  "+l)
		}
		out = append(out, truncNote(text)...)
	}
	section("output:", s.Stdout, styleFaint)
	section("stderr:", s.Stderr, styleFaint)
	section("value:", s.Value, styleFaint)
	section("error:", s.Error, styleError)
	if s.ImageCount > 0 {
		out = append(out, styleFaint.Render(fmt.Sprintf("images: %d (not shown)", s.ImageCount)))
	}
	if s.Status == localapi.StepInterrupted {
		out = append(out, styleWarn.Render("interrupted: result unknown"))
	}
	return out
}

func truncNote(t *localapi.BoundedText) []string {
	if t == nil || !t.Truncated {
		return nil
	}
	return []string{styleFaint.Render(fmt.Sprintf("… truncated: showing %s of %s", fmtBytes(len(t.Text)), fmtBytes(t.Bytes)))}
}

// Home

func (m *Model) homeLines() []string {
	var out []string
	if m.info == nil {
		out = append(out, styleWarn.Render("No data from the daemon."), "Start it: stead daemon --home "+m.home)
		if m.connErr != "" {
			out = append(out, styleFaint.Render(m.connErr))
		}
		return out
	}
	i := m.info
	slack := "off"
	if i.SlackEnabled {
		slack = "on"
	}
	out = append(out,
		styleBold.Render(i.Product),
		"Home:     "+i.Home,
		fmt.Sprintf("Service:  %s · pid %d · daemon %s · Slack %s", i.State, i.PID, shortID(i.DaemonInstance), slack),
		"Model:    "+modelText(i.DefaultModel),
		"Memory:   revision "+shortID(i.MemoryRevision),
		"",
		styleBold.Render("Now"),
	)
	now := len(out)
	for _, c := range m.roots {
		if c.Active {
			out = append(out, "  "+runGlyph(c.LastRun)+" "+line(c.Title, 40)+" · "+originLabel(c.Origin)+" · running"+m.since(c.LastRun))
		}
	}
	for _, tree := range m.work {
		for _, a := range tree.Agents {
			switch a.Status {
			case "pending", "running", "waiting":
				state := a.Status
				if state == "running" {
					state = fmtDur(m.agentElapsed(a))
				}
				out = append(out, "  "+agentGlyph(a.Status)+" subagent "+line(a.Name, 30)+" · "+state+" · "+line(a.Progress, 40))
			}
		}
	}
	for _, s := range m.shells {
		if s.Running {
			out = append(out, "  ● shell "+line(s.Command, 50))
		}
	}
	if next := m.nextJob(); next != nil {
		out = append(out, "  ⏲ next job: "+line(next.Name, 30)+" · "+m.when(*next.NextAt))
	}
	if len(out) == now {
		out = append(out, styleFaint.Render("  nothing running"))
	}
	out = append(out, "", styleBold.Render("Recent events"))
	if len(m.recent) == 0 {
		out = append(out, styleFaint.Render("  no events yet"))
	}
	for j := len(m.recent) - 1; j >= 0; j-- {
		e := m.recent[j]
		where := ""
		if e.event.ConversationID != "" {
			where = " · " + line(m.title(e.event.ConversationID), 40)
		}
		out = append(out, "  "+e.at.In(m.loc).Format("15:04:05")+" "+e.event.Kind+where)
	}
	return out
}

func (m *Model) nextJob() *localapi.Job {
	var next *localapi.Job
	for i := range m.jobs {
		j := &m.jobs[i]
		if j.Enabled && !j.Cancelled && j.NextAt != nil && (next == nil || j.NextAt.Before(*next.NextAt)) {
			next = j
		}
	}
	return next
}

// Work

func (m *Model) workDetail(w int) []string {
	item, ok := m.selectedWork()
	if !ok || item.kind == workHeader {
		return []string{styleFaint.Render("Select a subagent, job or shell.")}
	}
	var out []string
	field := func(name, value string) {
		if value != "" {
			out = append(out, line(name+": "+value, w))
		}
	}
	switch item.kind {
	case workAgent:
		a := item.agent
		out = append(out, styleBold.Render(line("Subagent "+a.Name, w)))
		field("Status", statusLabel(a.Status))
		field("Model", strings.TrimSpace(a.Model+" "+a.Thinking))
		field("Progress", a.Progress)
		field("Activity", a.Activity)
		field("Last tool", a.LastTool)
		field("Tool calls", fmt.Sprint(a.ToolCount))
		field("Elapsed", fmtDur(m.agentElapsed(a)))
		field("ID", a.ID)
		if a.Result != nil {
			out = append(out, "", styleBold.Render("Result"))
			out = append(out, wrap(a.Result.Text, w)...)
			out = append(out, truncNote(a.Result)...)
		}
		if a.Error != nil {
			out = append(out, "", styleError.Render("Error"))
			out = append(out, wrap(a.Error.Text, w)...)
			out = append(out, truncNote(a.Error)...)
		}
		out = append(out, "", styleFaint.Render("Enter in the list opens the subagent transcript"))
	case workJob:
		j := item.job
		out = append(out, styleBold.Render(line("Job "+j.Name, w)))
		field("Type", j.Kind)
		field("Schedule", j.Cron)
		if j.IntervalSeconds > 0 {
			field("Interval", fmtDur(int64(j.IntervalSeconds*float64(time.Second))))
		}
		field("Time zone", j.Timezone)
		if j.NextAt != nil {
			field("Next", m.when(*j.NextAt))
		}
		state := "enabled"
		if j.Cancelled {
			state = "cancelled"
		} else if !j.Enabled {
			state = "paused"
		}
		field("State", state)
		field("Delivery", j.DeliveryMode)
		field("Source", j.Source)
		field("Conversation", m.title(j.ConversationID))
		if o := j.LastOccurrence; o != nil {
			field("Last run", m.when(o.ScheduledAt)+" · "+o.Status+" "+o.DeliveryStatus)
			if o.Error != nil {
				out = append(out, styleError.Render(line("Error: "+o.Error.Text, w)))
			}
		}
	case workShell:
		s := item.shell
		out = append(out, styleBold.Render(line("Shell "+s.Command, w)))
		status := s.Status
		if s.ExitCode != nil {
			status += fmt.Sprintf(" · exit code %d", *s.ExitCode)
		}
		field("Status", status)
		field("PID", fmt.Sprint(s.PID))
		field("Directory", s.Cwd)
		if s.Persistent {
			field("Persistent", "yes (survives a conversation stop)")
		}
		field("Conversation", m.title(s.ConversationID))
		field("Started", m.when(s.CreatedAt))
		field("Error", s.Error)
		out = append(out, "", styleBold.Render("Output (last lines)"))
		switch {
		case m.tail == nil:
			out = append(out, styleFaint.Render("loading…"))
		case m.tail.Output.Text == "":
			out = append(out, styleFaint.Render("no output"))
		default:
			if m.tail.Output.Truncated {
				out = append(out, styleFaint.Render(fmt.Sprintf("… showing the end: %s of %s", fmtBytes(len(m.tail.Output.Text)), fmtBytes(m.tail.Output.Bytes))))
			}
			out = append(out, wrap(strings.TrimRight(m.tail.Output.Text, "\n"), w)...)
		}
	}
	return out
}

func (m *Model) agentElapsed(a localapi.WorkAgent) int64 {
	elapsed := int64(a.ElapsedSeconds * float64(time.Second))
	if a.Status == "running" && !m.workAt.IsZero() {
		elapsed += int64(m.now().Sub(m.workAt))
	}
	return elapsed
}

// Memory

func (m *Model) memoryDetail(w int) []string {
	out := []string{}
	rev := "revision " + shortID(m.mem.revision) + " (pinned)"
	out = append(out, styleBold.Render(line(rev, w)))
	if m.mem.latest != "" {
		out = append(out, styleWarn.Render(line("New revision "+shortID(m.mem.latest)+" available; press r to switch", w)))
	}
	switch {
	case m.mem.path != "" && m.mem.file != nil:
		out = append(out, styleBold.Render(line(m.mem.file.Path, w)), "")
		out = append(out, wrap(m.mem.file.Content.Text, w)...)
		out = append(out, truncNote(&m.mem.file.Content)...)
	case m.mem.path != "":
		out = append(out, styleFaint.Render("loading…"))
	case m.mem.listing != nil && m.mem.listing.Index != nil:
		out = append(out, styleBold.Render(line(m.mem.dir+"MEMORY.md", w)), "")
		out = append(out, wrap(m.mem.listing.Index.Text, w)...)
	case m.mem.listing == nil:
		out = append(out, styleFaint.Render("loading…"))
	default:
		out = append(out, styleFaint.Render("Select a file on the left."))
	}
	return out
}

// Health

func (m *Model) healthDetail(w int) []string {
	if m.timings == nil || len(m.timings.Runs) == 0 {
		return []string{styleFaint.Render("No run data for this conversation.")}
	}
	r := m.timings.Runs[min(m.cursor[secHealth], len(m.timings.Runs)-1)]
	out := []string{
		styleBold.Render(line("Run "+shortID(r.RunID)+" · "+statusLabel(r.Status), w)),
		line(fmt.Sprintf("Total %s · model %d calls %s · tools %d calls %s · other %s", fmtDur(m.wall(r)), r.ModelCalls, fmtDur(r.ModelNS), r.ToolCalls, fmtDur(r.ToolNS), fmtDur(r.IdleNS)), w),
	}
	if r.QueueNS != nil {
		out = append(out, line("Queue wait: "+fmtDur(*r.QueueNS), w))
	}
	if r.Failed > 0 {
		out = append(out, styleError.Render(fmt.Sprintf("Failed or interrupted calls: %d (error text is in the transcript step)", r.Failed)))
	}
	out = append(out, "", styleBold.Render("Events"))
	if m.runEvents == nil {
		return append(out, styleFaint.Render("loading…"))
	}
	for _, e := range m.runEvents.Events {
		text := fmt.Sprintf("%s %-5s %-9s %7s  %s", m.clock(e.StartedNS), e.Kind, e.Status, fmtDur(e.FinishedNS-e.StartedNS), line(e.Detail, w))
		switch e.Status {
		case "error":
			out = append(out, styleError.Render(cut("✗ "+text, w)))
		case "cancelled":
			out = append(out, styleWarn.Render(cut("■ "+text, w)))
		default:
			out = append(out, cut("  "+text, w))
		}
	}
	if len(m.runEvents.Events) == 0 {
		out = append(out, styleFaint.Render("no events"))
	}
	return out
}

// wall is the run's wall time; a running run counts up to now.
func (m *Model) wall(r localapi.RunTiming) int64 {
	if r.WallNS == 0 && r.Status == "running" && r.StartedNS > 0 {
		return m.now().UnixNano() - r.StartedNS
	}
	return r.WallNS
}

// Formatting

func modelText(s localapi.ModelSelection) string {
	text := s.Provider + "/" + s.Model
	if s.Thinking != "" {
		text += " (" + s.Thinking + ")"
	}
	return text
}

func runGlyph(r *localapi.RunState) string {
	if r == nil {
		return "·"
	}
	switch r.Status {
	case "running":
		return "●"
	case "failed":
		return "✗"
	case "interrupted":
		return "!"
	case "cancelled":
		return "■"
	}
	return "○"
}

func agentGlyph(status string) string {
	switch status {
	case "running":
		return "●"
	case "failed":
		return "✗"
	case "cancelled":
		return "■"
	case "completed":
		return "✓"
	}
	return "○"
}

func jobGlyph(j localapi.Job) string {
	switch {
	case j.Cancelled:
		return "■"
	case !j.Enabled:
		return "‖"
	}
	return "⏲"
}

func stepGlyph(status string) string {
	switch status {
	case localapi.StepOK:
		return "✓"
	case localapi.StepError:
		return "✗"
	case localapi.StepRunning:
		return "⧗"
	case localapi.StepInterrupted:
		return "?"
	}
	return status
}

func (m *Model) since(r *localapi.RunState) string {
	if r == nil || r.StartedAt == nil {
		return ""
	}
	if r.Status == "running" {
		return " " + fmtDur(int64(m.now().Sub(*r.StartedAt)))
	}
	if r.FinishedAt != nil {
		return " " + fmtDur(int64(r.FinishedAt.Sub(*r.StartedAt)))
	}
	return ""
}

func (m *Model) clock(ns int64) string {
	if ns == 0 {
		return "--:--:--"
	}
	return time.Unix(0, ns).In(m.loc).Format("15:04:05")
}

func (m *Model) when(t time.Time) string {
	return t.In(m.loc).Format("Jan 02 15:04")
}

func fmtDur(ns int64) string {
	d := time.Duration(ns)
	switch {
	case ns <= 0:
		return "—"
	case d < time.Second:
		return fmt.Sprintf("%dms", d.Milliseconds())
	case d < time.Minute:
		return fmt.Sprintf("%.1fs", d.Seconds())
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

func fmtBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1<<20:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}
	return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
}
