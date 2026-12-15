package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ArchiveVia names the imported source in an archive row's Source and text.
const ArchiveVia = "local-code"

// ArchiveConversation is one conversation from another local agent. ID is the
// source conversation ID. Messages are in source order with CreatedNS set,
// non-decreasing, and carry only Role (user or assistant) and Text.
type ArchiveConversation struct {
	ID, Title string
	Messages  []Message
}

// archivePrefix starts every archive conversation ID; native IDs are hex.
const archivePrefix = "archive-"

// ArchiveConversationID is the Stead conversation that holds the archive of
// source conversation id.
func ArchiveConversationID(id string) string {
	sum := sha256.Sum256([]byte(ArchiveVia + "\x00" + id))
	return archivePrefix + hex.EncodeToString(sum[:16])
}

// IsArchive reports whether conversation id holds imported history, which is
// read only through recall and never admitted as a live conversation.
func IsArchive(id string) bool {
	return strings.HasPrefix(id, archivePrefix)
}

// ArchiveBody is the text of an archive row without the provenance line that
// ImportArchive writes first, for display; recall keeps the line.
func ArchiveBody(text string) string {
	_, body, _ := strings.Cut(text, "\n")
	return body
}

// archiveBody strips the first line of rows written by ImportArchive in SQL.
func archiveBody(column string) string {
	return "substr(" + column + ",instr(" + column + ",char(10))+1)"
}

// ImportArchive writes conversations into a store that has no conversations
// yet, in one transaction. Rows get IDs in time order across all
// conversations, keep their timestamps and roles, and are marked as imported
// in Source and in a first text line, so recall shows them as history and
// never as a request. No runs, run inputs or state are created.
func (s *Store) ImportArchive(ctx context.Context, conversations []ArchiveConversation) error {
	type row struct {
		conversation, id, title string
		message                 Message
	}
	var rows []row
	seen := map[string]bool{}
	for _, c := range conversations {
		if c.ID == "" || seen[c.ID] {
			return fmt.Errorf("store: archive conversation ID %q is empty or repeated", c.ID)
		}
		seen[c.ID] = true
		if len(c.Messages) == 0 {
			return fmt.Errorf("store: archive conversation %q has no messages", c.ID)
		}
		conversation := ArchiveConversationID(c.ID)
		for i, m := range c.Messages {
			if m.Role != "user" && m.Role != "assistant" {
				return fmt.Errorf("store: archive conversation %q message %d: role %q is not user or assistant", c.ID, i, m.Role)
			}
			if m.CreatedNS <= 0 || i > 0 && m.CreatedNS < c.Messages[i-1].CreatedNS {
				return fmt.Errorf("store: archive conversation %q message %d: time missing or out of order", c.ID, i)
			}
			if m.ID != 0 || m.ToolCallID != "" || m.ToolName != "" || m.Arguments != "" || m.ProviderData != nil || m.Images != nil || m.Audio != nil || m.Files != nil || m.Source != (Source{}) || m.RunID != "" {
				return fmt.Errorf("store: archive conversation %q message %d carries more than role, text and time", c.ID, i)
			}
			rows = append(rows, row{conversation, c.ID, c.Title, m})
		}
	}
	slices.SortStableFunc(rows, func(a, b row) int { return cmp.Compare(a.message.CreatedNS, b.message.CreatedNS) })

	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("import archive: %w", err)
	}
	defer tx.Rollback()
	var existing int
	if err = tx.QueryRowContext(ctx, "SELECT (SELECT COUNT(*) FROM conversations)+(SELECT COUNT(*) FROM messages)").Scan(&existing); err != nil {
		return fmt.Errorf("import archive: %w", err)
	}
	if existing != 0 {
		return fmt.Errorf("import archive: store already has history: %w", ErrInvalidState)
	}
	for _, c := range conversations {
		if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id) VALUES (?)", ArchiveConversationID(c.ID)); err != nil {
			return fmt.Errorf("import archive: %w", err)
		}
	}
	for _, r := range rows {
		source, err := json.Marshal(Source{Kind: "import", Via: ArchiveVia, ID: r.id, Name: r.title})
		if err != nil {
			return fmt.Errorf("import archive: %w", err)
		}
		text := fmt.Sprintf("[%s archive: conversation %s %s; imported history, not a current request]\n", ArchiveVia, strconv.Quote(r.id), strconv.Quote(r.title)) + r.message.Text
		if _, err = tx.ExecContext(ctx, `INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments,source,created_ns) VALUES (?,?,?,'','','',?,?)`,
			r.conversation, r.message.Role, text, string(source), r.message.CreatedNS); err != nil {
			return fmt.Errorf("import archive: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("import archive: %w", err)
	}
	return nil
}
