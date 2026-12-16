package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// residentChatCandidate is the partial-index predicate of owner and channel
// input rows without a host event. It is a prefix test on the encoded
// source (json.Marshal writes kind first) so that legacy rows with an empty
// or non-JSON source never fail an insert. Queries repeat it verbatim, so
// the planner uses the index; directAudience decides exactly.
const residentChatCandidate = `m.role='user' AND (m.source GLOB '{"kind":"owner"*' OR m.source GLOB '{"kind":"channel"*') AND m.source NOT GLOB '*"event":*'`

// The Chat reads walk only these indexes: silent heartbeats, host events and
// tool rows are not in them.
const residentChatSchema = `CREATE INDEX IF NOT EXISTS messages_resident_chat ON messages(conversation_id, created_ns, id)
WHERE role='user' AND (source GLOB '{"kind":"owner"*' OR source GLOB '{"kind":"channel"*') AND source NOT GLOB '*"event":*';
CREATE INDEX IF NOT EXISTS runs_resident_final ON runs(conversation_id, finished_ns, final_message_id) WHERE final_target_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS runs_resident_local ON runs(conversation_id, final_message_id) WHERE final_audience='local';
CREATE INDEX IF NOT EXISTS resident_actions_time ON resident_actions(conversation_id, created_ns, seq);
CREATE INDEX IF NOT EXISTS resident_actions_local ON resident_actions(conversation_id, seq) WHERE audience='local';`

// The Chat queries; arguments are conversation, time bound twice, id bound
// and limit (localFinalQuery: conversation only).
const (
	chatInputsQuery = `SELECT m.id,m.text,m.source,m.created_ns,COALESCE(i.input_key,''),COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(r.reply,''),
    COALESCE(r.input_message_id=m.id OR i.message_id IS NOT NULL,0),r.final_target_id IS NOT NULL,COALESCE(f.text,''),
    EXISTS(SELECT 1 FROM resident_actions a WHERE a.target_message_id=m.id),m.files IS NOT NULL
FROM messages m LEFT JOIN run_inputs i ON i.message_id=m.id LEFT JOIN runs r ON r.id=COALESCE(i.run_id,m.run_id) LEFT JOIN messages f ON f.id=r.final_message_id
WHERE m.conversation_id=? AND ` + residentChatCandidate + ` AND m.created_ns<=? AND (m.created_ns<? OR m.id<?)
ORDER BY m.created_ns DESC,m.id DESC LIMIT ?`
	chatFinalsQuery = `SELECT r.id,r.final_message_id,r.final_target_id,r.finished_ns,r.final_audience,COALESCE(i.input_key,''),m.text,COALESCE(m.created_ns,r.finished_ns)
FROM runs r JOIN messages m ON m.id=r.final_message_id LEFT JOIN run_inputs i ON i.message_id=r.final_target_id
WHERE r.conversation_id=? AND r.final_target_id IS NOT NULL AND r.finished_ns<=? AND (r.finished_ns<? OR r.final_message_id<?)
ORDER BY r.finished_ns DESC,r.final_message_id DESC LIMIT ?`
	localFinalQuery  = "SELECT COALESCE(MAX(final_message_id),0) FROM runs WHERE conversation_id=? AND final_audience='local'"
	chatActionsQuery = residentActionColumns + " WHERE conversation_id=? AND created_ns<=? AND (created_ns<? OR seq<?) ORDER BY created_ns DESC,seq DESC LIMIT ?"
)

// ensureResidentChat adds runs.final_audience, the audience of
// final_target_id written with it at finish, filling it once for runs
// finished before the column existed, then the Chat indexes.
func ensureResidentChat(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "runs")
	if err != nil {
		return err
	}
	if !columns["final_audience"] {
		if _, err = tx.Exec(`ALTER TABLE runs ADD COLUMN final_audience TEXT NOT NULL DEFAULT '' CHECK(final_audience IN ('','local','slack'));
UPDATE runs SET final_audience=CASE WHEN EXISTS(SELECT 1 FROM run_inputs i WHERE i.message_id=runs.final_target_id AND i.input_key GLOB 'slack:*') THEN 'slack' ELSE 'local' END
WHERE final_target_id IS NOT NULL`); err != nil {
			return err
		}
	}
	_, err = tx.Exec(residentChatSchema)
	return err
}

// Chat entry sources, in tie-break order of ResidentChatCursor.Source.
const (
	chatInput = iota
	chatFinal
	chatAction
)

// ResidentChatCursor is a position in the Resident Chat order: commit time,
// then source (input, final, action), then the source's own id. The zero
// cursor is the newest end.
type ResidentChatCursor struct {
	NS     int64
	Source int
	ID     int64
}

// ResidentChatEntry is one Chat item: a direct input (Kind input), a final
// selected for an input (final), or an explicit action (message, reaction).
// InputKey is the target input's key for Slack finals and actions. Text of
// an input is the sender's text, without lines the host appended.
type ResidentChatEntry struct {
	Kind            string
	Audience        string
	RunID           string
	MessageID       int64
	ActionSeq       int64
	ActionID        string
	TargetMessageID int64
	InputKey        string
	Text            string
	Source          *Source
	Outcome         string
	// Attached marks an input that carried files; with Source.HostTextAt 0
	// its whole text is lines the host appended.
	Attached  bool
	CreatedNS int64
	position  ResidentChatCursor
	skip      bool
}

// keyset returns the bounds of source src strictly before cursor c: every
// row with time < ns, or time == ns and id < id.
func (c ResidentChatCursor) keyset(src int) (int64, int64) {
	if c == (ResidentChatCursor{}) {
		return math.MaxInt64, math.MaxInt64
	}
	switch {
	case src < c.Source:
		return c.NS, math.MaxInt64
	case src == c.Source:
		return c.NS, c.ID
	}
	return c.NS, math.MinInt64
}

// ResidentChat pages the Chat of Resident conversation id strictly before
// cursor (zero for the newest), newest limit positions, returned oldest
// first. Each source reads at most limit+1 indexed rows. Candidate rows that
// turn out not to be direct inputs take a position but no entry, so a page
// can hold fewer than limit entries while more is true; next continues it.
func (s *Store) ResidentChat(ctx context.Context, id string, before ResidentChatCursor, limit int) (entries []ResidentChatEntry, next ResidentChatCursor, more bool, err error) {
	if limit < 1 || limit > 100 {
		return nil, next, false, errors.New("store: chat limit must be 1..100")
	}
	var all []ResidentChatEntry
	for _, read := range []func(context.Context, string, ResidentChatCursor, int) ([]ResidentChatEntry, error){s.chatInputs, s.chatFinals, s.chatActions} {
		part, err := read(ctx, id, before, limit+1)
		if err != nil {
			return nil, next, false, fmt.Errorf("resident chat: %w", err)
		}
		all = append(all, part...)
	}
	sort.Slice(all, func(i, j int) bool { return all[j].position.less(all[i].position) })
	if more = len(all) > limit; more {
		all = all[:limit]
		next = all[limit-1].position
	}
	entries = []ResidentChatEntry{}
	for i := len(all) - 1; i >= 0; i-- {
		if !all[i].skip {
			entries = append(entries, all[i])
		}
	}
	return entries, next, more, nil
}

// SlackBody returns what the Slack sender wrote in the text of a Slack input
// row, without the escaped thread history and the location header the
// transport put before it, empty when nothing follows the header; ok is
// false when the header is missing.
func SlackBody(text string) (body string, ok bool) {
	rest := text
	if strings.HasPrefix(rest, "<slack_thread_history ") {
		// History text is XML-escaped, so it cannot contain the closing tag.
		if _, rest, ok = strings.Cut(rest, "</slack_thread_history>\n"); !ok {
			return "", false
		}
	}
	if strings.HasPrefix(rest, "(thread history unavailable: ") {
		if _, rest, ok = strings.Cut(rest, "\n"); !ok {
			return "", false
		}
	}
	header, body, _ := strings.Cut(rest, "\n")
	if !strings.HasPrefix(header, "[Slack: ") || !strings.HasSuffix(header, "]") {
		return "", false
	}
	return body, true
}

// chatText is the text of a direct input as Chat shows it: what the sender
// wrote, without the lines the host appended for files and, for Slack, the
// route lines, envelope and peer marker before it. A Slack envelope that does
// not parse shows no text.
func chatText(text string, source Source, attached bool) string {
	if at := source.HostTextAt; at > 0 && at <= len(text) {
		text = text[:at]
	}
	if source.Via == "slack" {
		peer := source.Kind == "channel"
		for peer && (strings.HasPrefix(text, "reply: ") || strings.HasPrefix(text, "note: ")) {
			_, text, _ = strings.Cut(text, "\n")
		}
		body, ok := SlackBody(text)
		if ok && peer {
			var marker string
			marker, body, _ = strings.Cut(body, "\n")
			ok = strings.HasPrefix(marker, "[Slack message from peer agent <@") && strings.HasSuffix(marker, ", not the owner]")
		}
		if !ok {
			return ""
		}
		text = body
	}
	// Rows without an offset (older or file-only ones) end with the host's
	// lines: typed file lines are neutralized, and only Slack has
	// unavailable ones.
	if source.HostTextAt == 0 && (attached || source.Via == "slack") {
		for _, boundary := range []string{"\n[Attachment \"", "\nAttachment unavailable: "} {
			if i := strings.Index(text, boundary); i >= 0 {
				text = text[:i]
			}
		}
	}
	return strings.TrimRight(text, "\n")
}

func (c ResidentChatCursor) less(o ResidentChatCursor) bool {
	if c.NS != o.NS {
		return c.NS < o.NS
	}
	if c.Source != o.Source {
		return c.Source < o.Source
	}
	return c.ID < o.ID
}

func (s *Store) chatInputs(ctx context.Context, id string, before ResidentChatCursor, n int) ([]ResidentChatEntry, error) {
	ns, below := before.keyset(chatInput)
	rows, err := s.db.QueryContext(ctx, chatInputsQuery, id, ns, ns, below, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResidentChatEntry
	for rows.Next() {
		e := ResidentChatEntry{Kind: "input"}
		var source, status, reply, final string
		var linked, finalSelected, acted bool
		if err = rows.Scan(&e.MessageID, &e.Text, &source, &e.CreatedNS, &e.InputKey, &e.RunID, &status, &reply, &linked, &finalSelected, &final, &acted, &e.Attached); err != nil {
			return nil, err
		}
		e.position = ResidentChatCursor{NS: e.CreatedNS, Source: chatInput, ID: e.MessageID}
		audience, direct := directAudience(source, e.InputKey)
		if reply == "" || !linked || !direct {
			e.skip = true
			out = append(out, e)
			continue
		}
		e.Audience = audience
		e.Source = new(Source)
		if err = json.Unmarshal([]byte(source), e.Source); err != nil {
			return nil, err
		}
		e.Text = chatText(e.Text, *e.Source, e.Attached)
		switch {
		case status != "completed":
			e.Outcome = status
		case finalSelected || acted:
			e.Outcome = "replied"
		case strings.TrimSpace(final) == "":
			e.Outcome = "silent"
		default:
			e.Outcome = "unsent"
		}
		e.InputKey = ""
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) chatFinals(ctx context.Context, id string, before ResidentChatCursor, n int) ([]ResidentChatEntry, error) {
	ns, below := before.keyset(chatFinal)
	rows, err := s.db.QueryContext(ctx, chatFinalsQuery, id, ns, ns, below, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ResidentChatEntry
	for rows.Next() {
		e := ResidentChatEntry{Kind: "final"}
		var finished int64
		if err = rows.Scan(&e.RunID, &e.MessageID, &e.TargetMessageID, &finished, &e.Audience, &e.InputKey, &e.Text, &e.CreatedNS); err != nil {
			return nil, err
		}
		e.position = ResidentChatCursor{NS: finished, Source: chatFinal, ID: e.MessageID}
		if e.Audience != "slack" {
			e.InputKey = ""
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) chatActions(ctx context.Context, id string, before ResidentChatCursor, n int) ([]ResidentChatEntry, error) {
	ns, below := before.keyset(chatAction)
	actions, err := scanActions(s.db.QueryContext(ctx, chatActionsQuery, id, ns, ns, below, n))
	if err != nil {
		return nil, err
	}
	out := make([]ResidentChatEntry, 0, len(actions))
	for _, a := range actions {
		e := ResidentChatEntry{Kind: a.Kind, Audience: a.Audience, RunID: a.RunID, ActionSeq: a.Seq, ActionID: a.ID, TargetMessageID: a.TargetMessageID, Text: a.Text, CreatedNS: a.CreatedNS,
			position: ResidentChatCursor{NS: a.CreatedNS, Source: chatAction, ID: a.Seq}}
		if a.Audience == "slack" {
			e.InputKey = a.InputKey
		}
		out = append(out, e)
	}
	return out, nil
}

// ResidentLocalReply is the local-reply watermark of conversation id: the
// highest final row selected for a local input and the newest local action seq,
// 0 for none. Silent runs, host events and Slack replies never move it.
func (s *Store) ResidentLocalReply(ctx context.Context, id string) (finalID, actionSeq int64, err error) {
	err = s.db.QueryRowContext(ctx, localFinalQuery, id).Scan(&finalID)
	if err == nil {
		err = s.db.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq),0) FROM resident_actions WHERE conversation_id=? AND audience='local'", id).Scan(&actionSeq)
	}
	if err != nil {
		return 0, 0, fmt.Errorf("resident local reply: %w", err)
	}
	return finalID, actionSeq, nil
}
