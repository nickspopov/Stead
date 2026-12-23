package tui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
)

var codeLabels = map[string]string{
	localapi.CodeInvalidRequest: "invalid request",
	localapi.CodeForbidden:      "access denied: the socket is not owned by this user",
	localapi.CodeReadOnly:       "conversation is read-only",
	localapi.CodeNotFound:       "not found",
	localapi.CodeConflict:       "conflicts with the current state",
	localapi.CodeStaleTarget:    "the run already changed or finished; nothing was stopped",
	localapi.CodeTooLarge:       "request too large",
	localapi.CodeUnsupported:    "the daemon does not support this action",
	localapi.CodeOverloaded:     "the daemon is overloaded; try again later",
	localapi.CodeUnavailable:    "runtime unavailable",
}

func errorText(err error) string {
	if apiErr := rejection(err); apiErr != nil {
		label, ok := codeLabels[apiErr.Code]
		if !ok {
			label = apiErr.Code
		}
		if apiErr.Message != "" {
			return label + " (" + line(apiErr.Message, 120) + ")"
		}
		return label
	}
	return line(err.Error(), 160)
}

// lookupDelay is the wait before the early receipt lookup.
var lookupDelay = 2 * time.Second

func (m *Model) onCommand(msg commandMsg) tea.Cmd {
	p := m.pending[msg.requestID]
	if p == nil {
		return nil
	}
	if msg.err != nil {
		apiErr := rejection(msg.err)
		switch {
		case apiErr == nil || apiErr.Details["outcome"] == "unknown":
			return m.unknown(p, msg.lookup)
		case apiErr.Accepted:
			p.state, p.note = pendingAccepted, errorText(msg.err)
			m.status = "Command accepted, but: " + p.note
			return m.afterAccepted(p)
		case msg.lookup && apiErr.Code == localapi.CodeNotFound:
			// The daemon never bound this request ID.
			return m.resend(p)
		default:
			m.reject(p, "Not accepted: "+errorText(msg.err)+".")
			return nil
		}
	}
	switch msg.receipt.Status {
	case localapi.ReceiptPending:
		if msg.lookup {
			// Bound but not admitted: only a POST lets the daemon admit it.
			return m.resend(p)
		}
		return m.unknown(p, false)
	case localapi.ReceiptRejected:
		m.reject(p, "Not accepted by the daemon.")
		return nil
	}
	p.state, p.receipt = pendingAccepted, msg.receipt
	return m.afterAccepted(p)
}

// resend posts the command again with the same request ID, which the daemon
// admits at most once.
func (m *Model) resend(p *pending) tea.Cmd {
	p.state = pendingSending
	return m.submitCmd(p)
}

// unknown marks a command whose admission is not known yet. Once per command
// its receipt is looked up shortly; later lookups happen on reconnect and on
// the background refresh. A lookup that finds the ID unbound or still pending
// resends it with the same request ID, until it is accepted or rejected.
func (m *Model) unknown(p *pending, lookedUp bool) tea.Cmd {
	p.state = pendingUnknown
	m.status = "Command awaiting confirmation; checking by the same request_id."
	if lookedUp || p.lookupScheduled {
		return nil
	}
	p.lookupScheduled = true
	lookup := m.lookupCmd(p.requestID)
	return tea.Tick(lookupDelay, func(time.Time) tea.Msg { return lookup() })
}

func (m *Model) lookupUnknown() []tea.Cmd {
	var cmds []tea.Cmd
	for _, id := range m.order {
		if m.pending[id].state == pendingUnknown {
			cmds = append(cmds, m.lookupCmd(id))
		}
	}
	return cmds
}

// reject forgets a command the daemon definitively did not admit and gives
// submitted text back to the composer, so nothing typed is lost.
func (m *Model) reject(p *pending, why string) {
	m.drop(p.requestID)
	m.status = why
	if p.kind != localapi.CommandInputSubmit {
		return
	}
	text := p.text
	if p.goal {
		text = "/goal " + text
	}
	if current := m.composer.Value(); current != "" && p.goal {
		m.composer.SetValue(current + "\n\n" + text)
		m.status += " The goal is back below your draft; send the two apart."
		return
	} else if current != "" {
		m.composer.SetValue(text + "\n" + current)
	} else {
		m.composer.SetValue(text)
	}
	m.status += " Text restored to the input."
}

func (m *Model) afterAccepted(p *pending) tea.Cmd {
	switch p.kind {
	case localapi.CommandConversationCreate:
		m.drop(p.requestID)
		m.status = "Created conversation “" + line(p.text, 40) + "”."
		if p.cwd != "" {
			m.lastCWD = p.cwd
			m.status = "Created conversation “" + line(p.text, 40) + "” in " + line(p.cwd, 60) + "."
		}
		m.section = secConversations
		m.filter[secConversations] = ""
		return tea.Batch(m.fetch(keyConvs), m.openConversation(p.receipt.ConversationID, true))
	case localapi.CommandConversationStop:
		m.drop(p.requestID)
		var done []string
		for _, s := range p.receipt.Scope {
			if label, ok := stopScopeLabels[s]; ok {
				done = append(done, label)
			} else {
				done = append(done, s)
			}
		}
		m.status = "Conversation stopped"
		if len(done) > 0 {
			m.status += ": " + strings.Join(done, ", ")
		}
		if p.receipt.Detail != "" {
			m.status += " (" + line(p.receipt.Detail, 80) + ")"
		}
		m.status += "."
		return tea.Batch(m.fetch(keySnapshot), m.fetch(keyConvs), m.fetch(keyWork))
	case localapi.CommandGoalPause, localapi.CommandGoalResume, localapi.CommandGoalClear:
		m.drop(p.requestID)
		m.status = map[string]string{localapi.CommandGoalPause: "Goal paused.", localapi.CommandGoalResume: "Goal resumed.", localapi.CommandGoalClear: "Goal cleared."}[p.kind]
		return tea.Batch(m.fetch(keySnapshot), m.fetch(keyConvs))
	case localapi.CommandModelSet:
		m.drop(p.requestID)
		m.status = "Model set to " + modelText(p.model) + "; applies from the next run."
		return tea.Batch(m.fetch(keySnapshot), m.fetch(keyConvs))
	}
	if p.mode == localapi.ModeSteer {
		m.status = "Accepted: the agent will read this at the next safe point."
	} else {
		m.status = "Queued."
	}
	if p.goal {
		m.status = "Goal sent; it is set when the agent reads it. " + m.status
	}
	return m.fetch(keySnapshot)
}
