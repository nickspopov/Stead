package agentimport

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nickspopov/stead/internal/store"
)

// History is the selected agent's visible top-level conversations as archive
// text. Omitted counts the agent's conversations left out by policy (hidden,
// subagent, agent-free or child conversations); Skipped counts the agent's
// conversations that could not be read or use an unsupported format. Warnings
// name what was skipped or altered, without message content.
type History struct {
	Conversations []store.ArchiveConversation
	Skipped       int
	Omitted       int
	Warnings      []string
}

const (
	historyMaxRecordBytes = 16 << 20
	historyMaxLabel       = 80
)

var (
	// Harness-injected blocks inside user messages; none of them is human text.
	historyInjected   = regexp.MustCompile(`(?s)<(system-reminder|system-alert|task-notification|skill-content|skill_content)(?:\s[^>]*)?>.*?</(?:system-reminder|system-alert|task-notification|skill-content|skill_content)>`)
	historyChannel    = regexp.MustCompile(`(?s)<channel-notification\s([^>]*)>(.*?)</channel-notification>`)
	historyAttr       = regexp.MustCompile(`([a-z_]+)="([^"]*)"`)
	historyContext    = regexp.MustCompile(`(?s)<thread-context\b[^>]*>.*?</thread-context>|<reply-context\b[^>]*/>|<reply-context\b[^>]*>.*?</reply-context>`)
	historyReaction   = regexp.MustCompile(`<reaction\s([^>]*)/>`)
	historyTranscript = regexp.MustCompile(`(?s)<attempted_transcription>(.*?)</attempted_transcription>`)
	historyAttach     = regexp.MustCompile(`(?s)<attachment\b[^>]*/>|<attachment\b[^>]*>.*?</attachment>`)
	historyMention    = regexp.MustCompile(`<mention id="[^"]*">([^<]*)</mention>`)
	// historyDelivered is the channel tool's receipt for a sent message.
	historyDelivered = regexp.MustCompile(`^(?:Message|Attachment) sent to [a-z]+ \(message_id: [^)\s]+\)$`)
	// historyGitPush is a plain push of at most one remote and one branch;
	// anything else in a shell command is summarized without its text.
	historyGitPush = regexp.MustCompile(`^git push(?: (?:-u|--set-upstream))?(?: [A-Za-z0-9_][A-Za-z0-9._-]*(?: [A-Za-z0-9_][A-Za-z0-9._/-]*)?)?$`)
)

type historyRecord struct {
	ID            string  `json:"id"`
	AgentID       *string `json:"agent_id"`
	Hidden        bool    `json:"hidden"`
	IsSubagent    bool    `json:"is_subagent"`
	AgentFree     bool    `json:"agent_free"`
	ParentAgentID *string `json:"parent_agent_id"`
	Summary       *string `json:"summary"`
}

type historyManifest struct {
	SchemaVersion int    `json:"schema_version"`
	MessageFormat string `json:"message_format"`
	ProviderStack string `json:"provider_stack"`
}

type historyEntry struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Message   *historyMessage `json:"message"`
}

type historyMessage struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Timestamp  *float64        `json:"timestamp"`
	ToolCallID string          `json:"toolCallId"`
	IsError    bool            `json:"isError"`
	Metadata   struct {
		CreatedAt  string          `json:"created_at"`
		Compaction json.RawMessage `json:"compaction"`
	} `json:"metadata"`
}

type historyPart struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// historySnapshot is one source message reduced to what the archive needs;
// image data and tool output are dropped while reading.
type historySnapshot struct {
	role       string
	parts      []historyPart
	createdNS  int64
	toolCallID string
	failed     bool
	delivered  bool
}

type historyChannelArgs struct {
	Channel string `json:"channel"`
	Action  string `json:"action"`
	ChatID  string `json:"chat_id"`
	Target  string `json:"target"`
	Message string `json:"message"`
}

// ReadHistory reads conversations/*/ under root (a snapshot of the source's
// local storage) and returns agentID's visible top-level conversations in
// chronological order. Only v2 session-entry transcripts are read.
func ReadHistory(ctx context.Context, root *os.Root, agentID string) (History, error) {
	var h History
	entries, err := fs.ReadDir(root.FS(), "conversations")
	if errors.Is(err, fs.ErrNotExist) {
		return h, nil
	}
	if err != nil {
		return h, err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return History{}, err
		}
		if entry.Type()&fs.ModeSymlink != 0 {
			h.Warnings = append(h.Warnings, fmt.Sprintf("conversations/%s: symbolic link not followed", entry.Name()))
			continue
		}
		if !entry.IsDir() {
			continue
		}
		if err := h.readConversation(ctx, root, entry.Name(), agentID); err != nil {
			return History{}, err
		}
	}
	slices.SortFunc(h.Conversations, func(a, b store.ArchiveConversation) int {
		return cmp.Or(cmp.Compare(a.Messages[0].CreatedNS, b.Messages[0].CreatedNS), strings.Compare(a.ID, b.ID))
	})
	return h, nil
}

func (h *History) readConversation(ctx context.Context, root *os.Root, dirName, agentID string) error {
	dir := path.Join("conversations", dirName)
	skip := func(format string, args ...any) {
		h.Skipped++
		h.Warnings = append(h.Warnings, dir+": "+fmt.Sprintf(format, args...))
	}
	data, err := historyReadFile(root, path.Join(dir, "conversation.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	var record historyRecord
	if err == nil {
		err = json.Unmarshal(data, &record)
	}
	if err != nil {
		// The owner is unknown, so this may be another agent's conversation.
		h.Warnings = append(h.Warnings, dir+": conversation record unreadable")
		return nil
	}
	if record.AgentID == nil || *record.AgentID != agentID {
		return nil
	}
	key := "conversation:" + record.ID
	if record.ID == "default" {
		key = "default:" + agentID
	}
	if record.ID == "" || base64.RawURLEncoding.EncodeToString([]byte(key)) != dirName {
		skip("directory name does not match the conversation record")
		return nil
	}
	if record.Hidden || record.IsSubagent || record.AgentFree || record.ParentAgentID != nil && *record.ParentAgentID != "" {
		h.Omitted++
		return nil
	}

	messagesName := path.Join(dir, "messages.jsonl")
	data, err = historyReadFile(root, path.Join(dir, "manifest.json"))
	if errors.Is(err, fs.ErrNotExist) {
		info, err := root.Lstat(messagesName)
		if err == nil && info.Size() > 0 {
			skip("unversioned legacy transcript is not supported")
		}
		return nil
	}
	var manifest historyManifest
	if err == nil {
		err = json.Unmarshal(data, &manifest)
	}
	if err != nil {
		skip("transcript manifest unreadable")
		return nil
	}
	if manifest.SchemaVersion != 2 || manifest.MessageFormat != "pi-session-entry-jsonl" || manifest.ProviderStack != "pi-ai" {
		skip("transcript format %d/%s is not supported", manifest.SchemaVersion, historyLabel(manifest.MessageFormat))
		return nil
	}

	snapshots, notes, err := historyReadTranscript(ctx, root, messagesName)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		skip("transcript unreadable")
		return nil
	}
	messages, more := historyRender(snapshots)
	for _, n := range append(notes, more...) {
		h.Warnings = append(h.Warnings, fmt.Sprintf("conversation %q: %s", record.ID, n))
	}
	if len(messages) == 0 {
		return nil
	}
	title := ""
	if record.Summary != nil {
		title = historyLabel(*record.Summary)
	}
	h.Conversations = append(h.Conversations, store.ArchiveConversation{ID: record.ID, Title: title, Messages: messages})
	return nil
}

// historyReadFile reads a regular file without following a final symlink.
func historyReadFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", name)
	}
	if info.Size() > historyMaxRecordBytes {
		return nil, fmt.Errorf("%s: too large", name)
	}
	return root.ReadFile(name)
}

// historyReadTranscript returns the latest snapshot of each message in the
// order the message first appeared; the source rewrites a message by appending
// a new entry with the same message ID. Compaction summaries repeat earlier
// history and are dropped.
func historyReadTranscript(ctx context.Context, root *os.Root, name string) ([]*historySnapshot, []string, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("%s: not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()

	var order []string
	byID := map[string]*historySnapshot{}
	unreadable, unsupported := 0, 0
	r := bufio.NewReader(f)
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return nil, nil, err
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			var e historyEntry
			switch {
			case json.Unmarshal(line, &e) != nil:
				unreadable++
			case e.Type == "session" || e.Type == "compaction":
			case e.Type != "message" || e.Message == nil || e.Message.ID == "":
				unsupported++
			case len(e.Message.Metadata.Compaction) > 0 && string(e.Message.Metadata.Compaction) != "null":
			default:
				s, ok := historySnapshotOf(e)
				if !ok {
					unsupported++
					break
				}
				if _, seen := byID[e.Message.ID]; !seen {
					order = append(order, e.Message.ID)
				}
				byID[e.Message.ID] = s
			}
		}
		if err == io.EOF {
			break
		}
	}
	snapshots := make([]*historySnapshot, len(order))
	for i, id := range order {
		snapshots[i] = byID[id]
	}
	var notes []string
	if unreadable > 0 {
		notes = append(notes, fmt.Sprintf("%d transcript lines are not valid JSON and were skipped", unreadable))
	}
	if unsupported > 0 {
		notes = append(notes, fmt.Sprintf("%d transcript entries of unsupported shape were skipped", unsupported))
	}
	return snapshots, notes, nil
}

func historySnapshotOf(e historyEntry) (*historySnapshot, bool) {
	m := e.Message
	if m.Role != "user" && m.Role != "assistant" && m.Role != "toolResult" {
		return nil, false
	}
	created, ok := historyTime(m.Metadata.CreatedAt)
	if !ok && m.Timestamp != nil && *m.Timestamp > 0 {
		created, ok = time.UnixMilli(int64(*m.Timestamp)), true
	}
	if !ok {
		if created, ok = historyTime(e.Timestamp); !ok {
			return nil, false
		}
	}
	s := &historySnapshot{role: m.Role, createdNS: created.UnixNano(), toolCallID: m.ToolCallID, failed: m.IsError}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		s.parts = []historyPart{{Type: "text", Text: text}}
	} else if json.Unmarshal(m.Content, &s.parts) != nil {
		return nil, false
	}
	if m.Role == "toolResult" {
		// Tool results only decide an outcome. The source records a returned
		// tool result as not failed whatever the tool's own status, so only
		// failures it marks (denials, interruptions) and the channel tool's
		// "Error:" and delivery receipt texts carry an outcome.
		first := ""
		if len(s.parts) > 0 && s.parts[0].Type == "text" {
			first = s.parts[0].Text
		}
		s.failed = s.failed || strings.HasPrefix(first, "Error:")
		s.delivered = !s.failed && historyDelivered.MatchString(first)
		s.parts = nil
	}
	for i := range s.parts {
		if s.parts[i].Type != "toolCall" {
			s.parts[i].Arguments = nil
		}
	}
	return s, true
}

func historyTime(value string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, value)
	return t, err == nil && t.UnixNano() > 0
}

type historyOutcome int

const (
	historyNoResult historyOutcome = iota
	historyReturned
	historyFailed
	historyConfirmed
)

// historyRender turns snapshots into archive rows. Times are kept in
// transcript order: a time earlier than the previous row's is raised to it.
func historyRender(snapshots []*historySnapshot) ([]store.Message, []string) {
	outcomes := map[string]historyOutcome{}
	for _, s := range snapshots {
		if s.role == "toolResult" && s.toolCallID != "" {
			o := historyReturned
			if s.failed {
				o = historyFailed
			} else if s.delivered {
				o = historyConfirmed
			}
			outcomes[s.toolCallID] = o
		}
	}
	outcome := func(id string) historyOutcome {
		if o, ok := outcomes[id]; ok {
			return o
		}
		base, _, _ := strings.Cut(id, "|")
		return outcomes[base]
	}

	var out []store.Message
	raised, unknownParts := 0, 0
	add := func(role, text string, created int64) {
		if text = strings.TrimSpace(text); text == "" {
			return
		}
		if n := len(out); n > 0 && created < out[n-1].CreatedNS {
			created = out[n-1].CreatedNS
			raised++
		}
		out = append(out, store.Message{Role: role, Text: text, CreatedNS: created})
	}
	for _, s := range snapshots {
		switch s.role {
		case "user":
			text, unknown := historyUserText(s.parts)
			unknownParts += unknown
			add("user", text, s.createdNS)
		case "assistant":
			var text, actions []string
			flush := func() {
				add("assistant", strings.Join(text, "\n"), s.createdNS)
				add("assistant", strings.Join(actions, "\n"), s.createdNS)
				text, actions = nil, nil
			}
			for _, p := range s.parts {
				switch p.Type {
				case "text":
					if len(actions) > 0 {
						flush()
					}
					text = append(text, p.Text)
				case "thinking":
				case "toolCall":
					line, sent := historyAction(p, outcome(p.ID))
					if sent {
						flush()
						add("assistant", line, s.createdNS)
					} else {
						actions = append(actions, line)
					}
				default:
					unknownParts++
				}
			}
			flush()
		}
	}
	var notes []string
	if unknownParts > 0 {
		notes = append(notes, fmt.Sprintf("%d message parts of unsupported type were skipped", unknownParts))
	}
	if raised > 0 {
		notes = append(notes, fmt.Sprintf("%d messages had times earlier than the message before them; they keep transcript order with the earlier message's time", raised))
	}
	return out, notes
}

func historyUserText(parts []historyPart) (string, int) {
	// Rich task results have the opening envelope, tool output and closing
	// envelope in separate parts. Filter the whole message, including media.
	var texts []string
	unknown := 0
	for _, p := range parts {
		switch p.Type {
		case "text":
			texts = append(texts, p.Text)
		case "image":
			texts = append(texts, "[1 image(s) not imported]")
		default:
			unknown++
		}
	}
	text := historyInjected.ReplaceAllString(strings.Join(texts, "\n\n"), "")
	text = historyChannel.ReplaceAllStringFunc(text, historyChannelText)
	return strings.TrimSpace(text), unknown
}

// historyChannelText renders a channel notification with its sender as an
// unverified channel attribution; thread and reply context quote other people
// and are dropped, attachments are counted.
func historyChannelText(notification string) string {
	m := historyChannel.FindStringSubmatch(notification)
	attrs := historyAttrs(m[1])
	body := historyContext.ReplaceAllString(m[2], "")
	var lines []string
	for _, r := range historyReaction.FindAllStringSubmatch(body, -1) {
		a := historyAttrs(r[1])
		lines = append(lines, fmt.Sprintf("[reaction %s: %s]", a["action"], a["emoji"]))
	}
	body = historyReaction.ReplaceAllString(body, "")
	attachments := historyAttach.FindAllString(body, -1)
	for _, attachment := range attachments {
		if m := historyTranscript.FindStringSubmatch(attachment); m != nil {
			lines = append(lines, "[automatic transcription] "+html.UnescapeString(m[1]))
		}
	}
	body = historyAttach.ReplaceAllString(body, "")
	body = html.UnescapeString(historyMention.ReplaceAllString(body, "$1"))
	if body = strings.TrimSpace(body); body != "" {
		lines = append(lines, body)
	}
	if len(attachments) > 0 {
		lines = append(lines, fmt.Sprintf("[%d attachment(s) not imported]", len(attachments)))
	}
	sender := cmp.Or(attrs["sender_id"], "unknown sender")
	if name := attrs["sender_name"]; name != "" {
		sender = fmt.Sprintf("%q (%s)", name, sender)
	}
	header := fmt.Sprintf("[via %s from %s; unverified channel sender]", attrs["source"], sender)
	return header + "\n" + strings.Join(lines, "\n")
}

func historyAttrs(s string) map[string]string {
	attrs := map[string]string{}
	for _, a := range historyAttr.FindAllStringSubmatch(s, -1) {
		attrs[a[1]] = historyLabel(html.UnescapeString(a[2]))
	}
	return attrs
}

// historyAction summarizes one tool call on one line without its arguments,
// except a channel send, whose body is what the channel was asked to deliver,
// and a plain git push. sent reports a channel send, which gets its own row.
func historyAction(call historyPart, o historyOutcome) (line string, sent bool) {
	name := historyLabel(call.Name)
	var args struct {
		historyChannelArgs
		Command string `json:"command"`
		Cmd     string `json:"cmd"`
	}
	known := json.Unmarshal(call.Arguments, &args) == nil
	switch {
	case known && (name == "MessageChannel" || name == "message_channel"):
		channel := historyLabel(args.Channel)
		if strings.EqualFold(strings.TrimSpace(args.Action), "send") && strings.TrimSpace(args.Message) != "" {
			to := cmp.Or(historyLabel(args.ChatID), historyLabel(args.Target), "unknown target")
			status := map[historyOutcome]string{
				historyConfirmed: "delivered; the channel returned a message ID",
				historyReturned:  "the tool returned without a delivery receipt",
				historyFailed:    "failed",
				historyNoResult:  "outcome not recorded",
			}[o]
			return fmt.Sprintf("[message to %s via %s: %s]\n%s", to, channel, status, args.Message), true
		}
		name = fmt.Sprintf("%s %s via %s", name, historyLabel(args.Action), channel)
	case known && (name == "Bash" || name == "exec_command"):
		if command := strings.TrimSpace(args.Command + args.Cmd); historyGitPush.MatchString(command) {
			name = fmt.Sprintf("%s `%s`", name, command)
		}
	}
	return fmt.Sprintf("[action] %s: %s", cmp.Or(name, "unnamed tool"), map[historyOutcome]string{
		historyConfirmed: "result recorded",
		historyReturned:  "result recorded",
		historyFailed:    "failed or denied",
		historyNoResult:  "no result recorded",
	}[o]), false
}

// historyLabel makes an untrusted value safe for a one-line label.
func historyLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > historyMaxLabel {
		s = string(r[:historyMaxLabel]) + "…"
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}
