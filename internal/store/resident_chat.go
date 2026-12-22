package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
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
// and limit (localFinalQuery: conversation only). Each source reads strictly
// before a keyset bound, newest first, and with the After query strictly
// after it, oldest first, through the same index.
const (
	chatInputsSelect = `SELECT m.id,m.text,m.source,m.created_ns,COALESCE(i.input_key,''),COALESCE(r.id,''),COALESCE(r.status,''),COALESCE(r.reply,''),
    COALESCE(r.input_message_id=m.id OR i.message_id IS NOT NULL,0),r.final_target_id IS NOT NULL,COALESCE(f.text,''),
    EXISTS(SELECT 1 FROM resident_actions a WHERE a.target_message_id=m.id),m.files IS NOT NULL
FROM messages m LEFT JOIN run_inputs i ON i.message_id=m.id LEFT JOIN runs r ON r.id=COALESCE(i.run_id,m.run_id) LEFT JOIN messages f ON f.id=r.final_message_id
WHERE m.conversation_id=? AND ` + residentChatCandidate
	chatInputsQuery      = chatInputsSelect + ` AND m.created_ns<=? AND (m.created_ns<? OR m.id<?) ORDER BY m.created_ns DESC,m.id DESC LIMIT ?`
	chatInputsAfterQuery = chatInputsSelect + ` AND m.created_ns>=? AND (m.created_ns>? OR m.id>?) ORDER BY m.created_ns,m.id LIMIT ?`
	chatFinalsSelect     = `SELECT r.id,r.final_message_id,r.final_target_id,r.finished_ns,r.final_audience,COALESCE(i.input_key,''),m.text,COALESCE(m.created_ns,r.finished_ns)
FROM runs r JOIN messages m ON m.id=r.final_message_id LEFT JOIN run_inputs i ON i.message_id=r.final_target_id
WHERE r.conversation_id=? AND r.final_target_id IS NOT NULL`
	chatFinalsQuery       = chatFinalsSelect + ` AND r.finished_ns<=? AND (r.finished_ns<? OR r.final_message_id<?) ORDER BY r.finished_ns DESC,r.final_message_id DESC LIMIT ?`
	chatFinalsAfterQuery  = chatFinalsSelect + ` AND r.finished_ns>=? AND (r.finished_ns>? OR r.final_message_id>?) ORDER BY r.finished_ns,r.final_message_id LIMIT ?`
	localFinalQuery       = "SELECT COALESCE(MAX(final_message_id),0) FROM runs WHERE conversation_id=? AND final_audience='local'"
	chatActionsQuery      = residentActionColumns + " WHERE conversation_id=? AND created_ns<=? AND (created_ns<? OR seq<?) ORDER BY created_ns DESC,seq DESC LIMIT ?"
	chatActionsAfterQuery = residentActionColumns + " WHERE conversation_id=? AND created_ns>=? AND (created_ns>? OR seq>?) ORDER BY created_ns,seq LIMIT ?"
)

// ensureResidentChat adds runs.final_audience, the audience of
// final_target_id written with it at finish, filling it once for runs
// finished before the column existed, then the Chat indexes. In an ordinary
// conversation it is 'local' for a final that answers in the local chat.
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
	// Quote and Artifacts are filled by ResidentChatDetails.
	Quote     *ResidentChatQuote
	Artifacts []Artifact
	position  ResidentChatCursor
	skip      bool
}

// ResidentChatQuote is the Chat item an entry answers or replies to: the
// input a final or message action answers (Author owner, or peer for a
// Slack peer's input), or the agent message an owner input replies to
// (Author agent). Text is its Chat text as
// an Excerpt of QuoteRunes; Missing marks a target that no longer resolves.
type ResidentChatQuote struct {
	Key     string
	Author  string
	Text    string
	Missing bool
}

// QuoteRunes bounds the text of a ResidentChatQuote.
const QuoteRunes = 200

// keyset returns the bounds of source src strictly before cursor c: every
// row with time < ns, or time == ns and id < id. The same bounds select the
// rows strictly after a nonzero c with the reversed comparisons.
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
	all, more, err := s.chatRange(ctx, id, before, limit, false)
	if err != nil {
		return nil, next, false, err
	}
	if more {
		next = all[limit-1].position
	}
	slices.Reverse(all)
	return kept(all), next, more, nil
}

// ResidentChatWindow is a Chat page read after a cursor or around an item,
// oldest first. Older is the oldest position it read (continue with
// ResidentChat when HasOlder), Newer the newest (continue with
// ResidentChatAfter when HasNewer), zero when it read none.
type ResidentChatWindow struct {
	Entries  []ResidentChatEntry
	Older    ResidentChatCursor
	HasOlder bool
	Newer    ResidentChatCursor
	HasNewer bool
}

// ResidentChatAfter pages the Chat of id strictly after nonzero cursor
// after, the oldest limit positions, oldest first. The cursor's own item is
// older, so HasOlder is true.
func (s *Store) ResidentChatAfter(ctx context.Context, id string, after ResidentChatCursor, limit int) (ResidentChatWindow, error) {
	if limit < 1 || limit > 100 || after == (ResidentChatCursor{}) {
		return ResidentChatWindow{}, errors.New("store: chat limit must be 1..100 after a position")
	}
	all, more, err := s.chatRange(ctx, id, after, limit, true)
	if err != nil {
		return ResidentChatWindow{}, err
	}
	w := ResidentChatWindow{Entries: kept(all), Older: after, HasOlder: true, HasNewer: more}
	if len(all) > 0 {
		w.Older, w.Newer = all[0].position, all[len(all)-1].position
	}
	return w, nil
}

// ResidentChatAround reads the Chat of id around the item with Chat key key
// (m:<message id> input, f:<message id> final, a:<seq> message action):
// (limit-1)/2 positions strictly before it, the item, and the rest after it,
// oldest first. ErrNotFound when key names no Chat item of id; a reaction is
// none. The item is found by point lookups.
func (s *Store) ResidentChatAround(ctx context.Context, id, key string, limit int) (ResidentChatWindow, error) {
	if limit < 1 || limit > 100 {
		return ResidentChatWindow{}, errors.New("store: chat limit must be 1..100")
	}
	at, err := s.chatPosition(ctx, id, key)
	if err != nil {
		return ResidentChatWindow{}, err
	}
	older := (limit - 1) / 2
	before, hasOlder, err := s.chatRange(ctx, id, at, older, false)
	if err != nil {
		return ResidentChatWindow{}, err
	}
	// Nothing of the item's source lies between ID-1 and ID at its time, so
	// the positions after this bound start with the item itself.
	after, hasNewer, err := s.chatRange(ctx, id, ResidentChatCursor{NS: at.NS, Source: at.Source, ID: at.ID - 1}, limit-older, true)
	if err != nil {
		return ResidentChatWindow{}, err
	}
	if len(after) == 0 || after[0].position != at || after[0].skip || after[0].Kind == "reaction" {
		return ResidentChatWindow{}, fmt.Errorf("chat item %s: %w", key, ErrNotFound)
	}
	w := ResidentChatWindow{Older: at, HasOlder: hasOlder, Newer: after[len(after)-1].position, HasNewer: hasNewer}
	if len(before) > 0 {
		w.Older = before[len(before)-1].position
	}
	slices.Reverse(before)
	w.Entries = append(kept(before), kept(after)...)
	return w, nil
}

// chatKey splits a Chat key, m:<message id>, f:<message id> or a:<action
// seq>, into its kind and id; ok only for a positive id in canonical decimal.
func chatKey(key string) (kind string, id int64, ok bool) {
	kind, n, _ := strings.Cut(key, ":")
	id, err := strconv.ParseInt(n, 10, 64)
	ok = err == nil && id > 0 && strconv.FormatInt(id, 10) == n && (kind == "m" || kind == "f" || kind == "a")
	return kind, id, ok
}

// chatPosition resolves a Chat key of conversation id to its position.
func (s *Store) chatPosition(ctx context.Context, id, key string) (ResidentChatCursor, error) {
	kind, n, ok := chatKey(key)
	at := ResidentChatCursor{ID: n}
	if !ok {
		return at, fmt.Errorf("chat key %q: %w", key, ErrNotFound)
	}
	var err error
	var ns sql.Null[int64]
	switch kind {
	case "m":
		at.Source = chatInput
		err = s.db.QueryRowContext(ctx, "SELECT created_ns FROM messages WHERE id=? AND conversation_id=?", at.ID, id).Scan(&ns)
	case "f":
		at.Source = chatFinal
		err = s.db.QueryRowContext(ctx, `SELECT r.finished_ns FROM messages m JOIN runs r ON r.id=m.run_id
WHERE m.id=? AND m.conversation_id=? AND r.final_message_id=m.id AND r.final_target_id IS NOT NULL`, at.ID, id).Scan(&ns)
	case "a":
		at.Source = chatAction
		err = s.db.QueryRowContext(ctx, "SELECT created_ns FROM resident_actions WHERE seq=? AND conversation_id=?", at.ID, id).Scan(&ns)
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && !ns.Valid {
		return at, fmt.Errorf("chat key %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return at, fmt.Errorf("resident chat: %w", err)
	}
	at.NS = ns.V
	return at, nil
}

// chatRange reads up to n positions of the Chat of id next to cursor:
// strictly before it, newest first, or with after strictly after it, oldest
// first. Skipped positions are included; more reports further ones. Each
// source reads at most n+1 indexed rows.
func (s *Store) chatRange(ctx context.Context, id string, cursor ResidentChatCursor, n int, after bool) ([]ResidentChatEntry, bool, error) {
	var all []ResidentChatEntry
	for _, read := range []func(context.Context, string, ResidentChatCursor, int, bool) ([]ResidentChatEntry, error){s.chatInputs, s.chatFinals, s.chatActions} {
		part, err := read(ctx, id, cursor, n+1, after)
		if err != nil {
			return nil, false, fmt.Errorf("resident chat: %w", err)
		}
		all = append(all, part...)
	}
	sort.Slice(all, func(i, j int) bool {
		if after {
			return all[i].position.less(all[j].position)
		}
		return all[j].position.less(all[i].position)
	})
	if len(all) > n {
		return all[:n], true, nil
	}
	return all, false, nil
}

// kept drops the skipped positions of entries.
func kept(entries []ResidentChatEntry) []ResidentChatEntry {
	out := []ResidentChatEntry{}
	for _, e := range entries {
		if !e.skip {
			out = append(out, e)
		}
	}
	return out
}

// ResidentChatDetails fills the quotes of entries, a page of the Chat of
// id, and the artifacts of its message actions, by point lookups.
func (s *Store) ResidentChatDetails(ctx context.Context, id string, entries []ResidentChatEntry) (err error) {
	quotes := map[string]*ResidentChatQuote{}
	for i := range entries {
		e := &entries[i]
		var key string
		switch {
		case (e.Kind == "final" || e.Kind == "message") && e.TargetMessageID != 0:
			key = "m:" + strconv.FormatInt(e.TargetMessageID, 10)
		case e.Kind == "input" && e.Source != nil && e.Source.ReplyTo != "":
			key = e.Source.ReplyTo
		}
		if key != "" {
			if quotes[key] == nil {
				q, err := s.chatQuote(ctx, id, key)
				if err != nil {
					return fmt.Errorf("resident chat quote: %w", err)
				}
				quotes[key] = &q
			}
			e.Quote = quotes[key]
		}
		if e.Kind == "message" {
			if e.Artifacts, err = s.actionArtifacts(ctx, e.ActionSeq); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) chatQuote(ctx context.Context, id, key string) (ResidentChatQuote, error) {
	q := ResidentChatQuote{Key: key, Author: "agent"}
	if kind, messageID, _ := chatKey(key); kind == "m" {
		var text, source string
		var attached bool
		err := s.db.QueryRowContext(ctx, "SELECT text,source,files IS NOT NULL FROM messages WHERE id=? AND conversation_id=?", messageID, id).Scan(&text, &source, &attached)
		if errors.Is(err, sql.ErrNoRows) {
			q.Author, q.Missing = "owner", true
			return q, nil
		}
		var src Source
		if err == nil && source != "" {
			err = json.Unmarshal([]byte(source), &src)
		}
		q.Author, q.Text = quoteAuthor(src), Excerpt(chatText(text, src, attached), QuoteRunes)
		return q, err
	}
	target, err := replyTarget(ctx, s.db, id, key)
	if q.Missing = errors.Is(err, ErrNotFound); q.Missing {
		return q, nil
	}
	q.Text = Excerpt(target.Text, QuoteRunes)
	return q, err
}

// quoteAuthor is who wrote a direct input: owner, or peer for any other
// sender (a Slack channel peer).
func quoteAuthor(src Source) string {
	if src.Kind == "owner" {
		return "owner"
	}
	return "peer"
}

// ReplyTarget is the agent message an owner input replies to
// (Source.ReplyTo): a final selected for an input (MessageID) or an explicit
// message action (ActionID) in the Resident, or an agent prose message of an
// ordinary conversation (MessageID, Ordinary). Text is the agent's whole text.
type ReplyTarget struct {
	MessageID int64
	ActionID  string
	Text      string
	Ordinary  bool
}

// ResidentReplyTarget resolves key, f:<message id> or a:<action seq>, to an
// agent message of the Chat of conversation id by a point lookup; ErrNotFound
// when it names none. An m: key never names a Resident reply target: the
// Resident's other agent text is Activity, not published to its Chat.
func (s *Store) ResidentReplyTarget(ctx context.Context, id, key string) (ReplyTarget, error) {
	if kind, _, _ := chatKey(key); kind == "m" {
		return ReplyTarget{}, fmt.Errorf("reply target %q: %w", key, ErrNotFound)
	}
	return replyTarget(ctx, s.db, id, key)
}

func replyTarget(ctx context.Context, q queryer, id, key string) (ReplyTarget, error) {
	var t ReplyTarget
	kind, seq, ok := chatKey(key)
	var err error
	switch {
	case ok && kind == "f":
		t.MessageID = seq
		err = q.QueryRowContext(ctx, `SELECT m.text FROM messages m JOIN runs r ON r.id=m.run_id
WHERE m.id=? AND m.conversation_id=? AND r.final_message_id=m.id AND r.final_target_id IS NOT NULL`, seq, id).Scan(&t.Text)
	case ok && kind == "a":
		err = q.QueryRowContext(ctx, "SELECT id,text FROM resident_actions WHERE seq=? AND conversation_id=? AND kind='message'", seq, id).Scan(&t.ActionID, &t.Text)
	case ok && kind == "m":
		t.MessageID, t.Ordinary = seq, true
		err = q.QueryRowContext(ctx, `SELECT text FROM messages WHERE id=? AND conversation_id=? AND `+replyableMessage, seq, id).Scan(&t.Text)
	default:
		err = sql.ErrNoRows
	}
	if errors.Is(err, sql.ErrNoRows) {
		return ReplyTarget{}, fmt.Errorf("reply target %q: %w", key, ErrNotFound)
	}
	if err != nil {
		return ReplyTarget{}, fmt.Errorf("reply target: %w", err)
	}
	return t, nil
}

// Excerpt is text on one line, whitespace runs as single spaces, cut to its
// first n runes with "…" when longer.
func Excerpt(text string, n int) string {
	excerpt, _ := ExcerptCut(text, n)
	return excerpt
}

// ExcerptCut is Excerpt and whether it cut the text.
func ExcerptCut(text string, n int) (string, bool) {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) <= n {
		return text, false
	}
	return string([]rune(text)[:n]) + "…", true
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

func (s *Store) chatInputs(ctx context.Context, id string, cursor ResidentChatCursor, n int, after bool) ([]ResidentChatEntry, error) {
	ns, bound := cursor.keyset(chatInput)
	query := chatInputsQuery
	if after {
		query = chatInputsAfterQuery
	}
	rows, err := s.db.QueryContext(ctx, query, id, ns, ns, bound, n)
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

func (s *Store) chatFinals(ctx context.Context, id string, cursor ResidentChatCursor, n int, after bool) ([]ResidentChatEntry, error) {
	ns, bound := cursor.keyset(chatFinal)
	query := chatFinalsQuery
	if after {
		query = chatFinalsAfterQuery
	}
	rows, err := s.db.QueryContext(ctx, query, id, ns, ns, bound, n)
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

func (s *Store) chatActions(ctx context.Context, id string, cursor ResidentChatCursor, n int, after bool) ([]ResidentChatEntry, error) {
	ns, bound := cursor.keyset(chatAction)
	query := chatActionsQuery
	if after {
		query = chatActionsAfterQuery
	}
	actions, err := scanActions(s.db.QueryContext(ctx, query, id, ns, ns, bound, n))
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
