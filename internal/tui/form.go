package tui

import (
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/nickspopov/stead/internal/localapi"
)

// modelForm is a new conversation (create) or a model change of an open
// conversation, filled step by step by the prompts.
type modelForm struct {
	create       bool
	name, cwd    string                  // create
	conversation string                  // model.set target
	current      localapi.ModelSelection // the selection the form starts from
	model        *localapi.CatalogModel  // nil: the home default (create only)
}

// choice is one line of the model or thinking picker.
type choice struct {
	label string
	model *localapi.CatalogModel
	level string
}

func (m *Model) startCreate() tea.Cmd {
	if !m.can(localapi.CommandConversationCreate) {
		m.status = "The daemon does not support creating conversations."
		return nil
	}
	m.form = &modelForm{create: true, current: m.info.DefaultModel}
	return m.ask(promptName, "new conversation name", "")
}

func (m *Model) startModelEdit() tea.Cmd {
	c, ok := m.openConv()
	switch {
	case m.section != secConversations || !ok:
		m.status = "Open a conversation to change its model."
	case !m.writable():
		m.status = "This conversation is read-only."
	case !m.can(localapi.CommandModelSet):
		m.status = "The daemon does not support changing the model."
	default:
		m.form = &modelForm{conversation: c.ID, current: c.Model}
		return m.openModelPicker()
	}
	return nil
}

func (m *Model) ask(p prompt, placeholder, value string) tea.Cmd {
	m.prompt = p
	m.pickCursor = 0
	m.input.Placeholder = placeholder
	m.input.SetValue(value)
	return m.input.Focus()
}

func (m *Model) openModelPicker() tea.Cmd {
	focus := m.ask(promptModel, "type to filter", "")
	m.pointAtCurrentModel()
	return tea.Batch(m.fetch(keyModels), focus)
}

// pointAtCurrentModel puts the model picker cursor on the conversation's
// current model, so Enter keeps it.
func (m *Model) pointAtCurrentModel() {
	if m.prompt != promptModel || m.form.create || m.input.Value() != "" {
		return
	}
	for i, c := range m.choices() {
		if c.model != nil && c.model.Provider == m.form.current.Provider && c.model.ID == m.form.current.Model {
			m.pickCursor = i
		}
	}
}

// choices are the picker lines matching the filter typed into the input.
func (m *Model) choices() []choice {
	var all []choice
	switch m.prompt {
	case promptModel:
		if m.form.create {
			all = append(all, choice{label: "home default: " + modelText(m.form.current)})
		}
		if m.catalog != nil {
			for i := range m.catalog.Models {
				model := &m.catalog.Models[i]
				all = append(all, choice{label: model.Provider + "/" + model.ID + " · " + model.Name, model: model})
			}
		}
	case promptThinking:
		all = append(all, choice{label: m.keepThinking()})
		for _, level := range m.form.model.ThinkingLevels {
			all = append(all, choice{label: level, level: level})
		}
	}
	query := strings.ToLower(strings.TrimSpace(m.input.Value()))
	var out []choice
	for _, c := range all {
		if strings.Contains(strings.ToLower(c.label), query) {
			out = append(out, c)
		}
	}
	return out
}

// keepThinking labels an empty thinking value: the create default or, for
// model.set, the conversation's current level.
func (m *Model) keepThinking() string {
	label := "unchanged"
	if m.form.create {
		label = "home default"
	}
	if m.form.current.Thinking != "" {
		label += " (" + m.form.current.Thinking + ")"
	}
	return label
}

// formKey handles a key in the working directory, picker and typed thinking
// prompts. Esc cancels the whole form.
func (m *Model) formKey(msg tea.KeyMsg) tea.Cmd {
	picking := m.prompt == promptModel || m.prompt == promptThinking
	switch msg.String() {
	case "esc":
		m.closeForm()
		return nil
	case "up", "ctrl+p":
		if picking {
			m.pickCursor = max(0, m.pickCursor-1)
			return nil
		}
	case "down", "ctrl+n":
		if picking {
			m.pickCursor = max(0, min(m.pickCursor+1, len(m.choices())-1))
			return nil
		}
	case "enter":
		value := strings.TrimSpace(m.input.Value())
		switch m.prompt {
		case promptName:
			if value == "" {
				m.closeForm()
				return nil
			}
			m.form.name = value
			return m.ask(promptCWD, "absolute path; empty = your home directory", m.lastCWD)
		case promptCWD:
			m.form.cwd = value
			return m.openModelPicker()
		case promptThinkingText:
			return m.finishForm(value)
		}
		choices := m.choices()
		if len(choices) == 0 {
			return nil
		}
		return m.choose(choices[min(m.pickCursor, len(choices)-1)])
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(msg)
	if picking {
		m.pickCursor = 0
	}
	return cmd
}

func (m *Model) choose(c choice) tea.Cmd {
	if m.prompt == promptThinking {
		return m.finishForm(c.level)
	}
	m.form.model = c.model
	switch {
	case c.model == nil:
		return m.finishForm("")
	case len(c.model.ThinkingLevels) > 0:
		return m.ask(promptThinking, "type to filter", "")
	}
	return m.ask(promptThinkingText, "thinking level; empty = "+m.keepThinking(), "")
}

func (m *Model) closeForm() {
	m.prompt, m.form = promptNone, nil
	m.input.Blur()
}

func (m *Model) finishForm(thinking string) tea.Cmd {
	f := m.form
	m.closeForm()
	var selection localapi.ModelSelection
	if f.model != nil {
		selection = localapi.ModelSelection{Provider: f.model.Provider, Model: f.model.ID, Thinking: thinking}
	}
	if f.create {
		return m.send(&pending{kind: localapi.CommandConversationCreate, text: f.name, cwd: f.cwd, model: selection})
	}
	return m.send(&pending{kind: localapi.CommandModelSet, conversation: f.conversation, model: selection})
}

// pickerLines is the overlay of the model and thinking pickers, a window of
// at most rows choices around the cursor.
func (m *Model) pickerLines(rows int) []string {
	title := "Model for the new conversation"
	switch {
	case m.prompt == promptThinking:
		title = "Thinking level for " + m.form.model.Provider + "/" + m.form.model.ID
	case !m.form.create:
		title = "Model for this conversation (applies from the next run)"
	}
	lines := []string{title, ""}
	choices := m.choices()
	switch {
	case m.prompt == promptModel && m.catalog == nil:
		return append(lines, "Loading the model catalog…")
	case len(choices) == 0:
		return append(lines, "No match.")
	}
	cursor := min(m.pickCursor, len(choices)-1)
	start := max(0, min(cursor-rows/2, len(choices)-rows))
	for i := start; i < len(choices) && i < start+rows; i++ {
		mark := "  "
		if i == cursor {
			mark = "› "
		}
		lines = append(lines, mark+choices[i].label)
	}
	return lines
}
