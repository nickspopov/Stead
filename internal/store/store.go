// Package store persists conversation history and execution state in SQLite.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"modernc.org/sqlite"
)

var (
	ErrNotFound     = errors.New("store: not found")
	ErrInvalidState = errors.New("store: invalid state")
)

// Message is one history item. Tool fields are preserved without interpretation.
type Message struct {
	ID           int64           `json:"id,omitempty"`
	Role         string          `json:"role"`
	Text         string          `json:"text"`
	ToolCallID   string          `json:"toolCallId,omitempty"`
	ToolName     string          `json:"toolName,omitempty"`
	Arguments    string          `json:"arguments,omitempty"`
	ProviderData json.RawMessage `json:"providerData,omitempty"`
	Images       json.RawMessage `json:"images,omitempty"`
	// Audio is one {mimeType,data} object; base64 data leaves the store only
	// through Messages, which builds provider requests.
	Audio json.RawMessage `json:"audio,omitempty"`
	// Files lists an owner row's attachments in input order (input.File JSON),
	// written by the engine from the host-bound staged files; the transcript
	// reads cards from it, never from Text.
	Files json.RawMessage `json:"-"`
	// Provenance is written with the row and read through MessageView; it is
	// never part of provider or recall payloads.
	Source    Source `json:"-"`
	CreatedNS int64  `json:"-"`
	RunID     string `json:"-"`
	// Reply is Source.ReplyTo resolved when the row is read for a model
	// request; nil without one or when it no longer resolves.
	Reply *ReplyTarget `json:"-"`
	// States are state values written in the transaction that stores the row,
	// for a record that must not exist without it; never read back.
	States map[string]json.RawMessage `json:"-"`
}

// Source records who or what produced a history row (kinds in
// localapi.Source; a channel row has Via channel, ID message id, Name sender
// and Relation trust). The zero value is stored as an empty string, which is
// also how pre-provenance rows read.
type Source struct {
	Kind     string `json:"kind,omitempty"`
	Via      string `json:"via,omitempty"`
	ID       string `json:"id,omitempty"`
	Name     string `json:"name,omitempty"`
	Relation string `json:"relation,omitempty"`
	Event    string `json:"event,omitempty"`
	JobKind  string `json:"job_kind,omitempty"`
	Status   string `json:"status,omitempty"`
	Update   bool   `json:"update,omitempty"`
	// WorkID is the task work that admitted the row; RequestID the local
	// client request (input.submit, channel.deliver) behind that work.
	WorkID    string `json:"work_id,omitempty"`
	RequestID string `json:"request_id,omitempty"`
	// OriginRequestID is the RequestID of the input whose run, directly or
	// through commands and subagents, caused this continuation; empty when
	// that cause is unknown or the causing run absorbed input of other requests.
	OriginRequestID string `json:"origin_request_id,omitempty"`
	// HostTextAt is the byte offset in an input row's text where lines the
	// host appended (attachment paths and errors) begin; zero when none.
	HostTextAt int `json:"host_text_at,omitempty"`
	// VoiceContext is the earlier voice dialogue of a Via voice owner row.
	// Only the engine's model request shows it; reads for clients and recall
	// leave it out.
	VoiceContext string `json:"voice_context,omitempty"`
	// ReplyTo is the key of the agent message an owner input replies to:
	// f:<final message id> or a:<action seq> in the Resident, m:<message id>
	// of agent prose in an ordinary conversation. Only the key is kept; its
	// text is resolved from the target (Message.Reply).
	ReplyTo string `json:"reply_to,omitempty"`
	// ReminderID is the reminder an owner input kicks off.
	ReminderID string `json:"reminder_id,omitempty"`
	// ReminderNote is the host's note about reminders shown to the owner
	// before this owner message, set when the row is stored. Like
	// VoiceContext, only model requests show it.
	ReminderNote string `json:"reminder_note,omitempty"`
	// Goal marks an owner input whose text is the conversation's new goal;
	// GoalReplaces is the unfinished goal it takes the place of, if any. The
	// goal is created when the row is stored (Message.States).
	Goal         bool   `json:"goal,omitempty"`
	GoalReplaces string `json:"goal_replaces,omitempty"`
}

type Store struct {
	db     *sql.DB
	writer sync.Mutex
}

// Open opens a filesystem path, or :memory:. The parent directory must exist.
func Open(path string) (*Store, error) {
	return OpenWithConnector(path, sqlite.NewConnector)
}

// OpenWithConnector lets callers instrument SQLite connections without changing
// the store DSN, connection limits or schema initialization.
func OpenWithConnector(path string, connect func(string) (driver.Connector, error)) (*Store, error) {
	if path == "" {
		return nil, errors.New("store: empty path")
	}
	const pragmas = "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	var dsn string
	if path == ":memory:" {
		dsn = "file::memory:?mode=memory&" + pragmas
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("store path: %w", err)
		}
		dsn = (&url.URL{Scheme: "file", Path: absolute}).String() + "?" + pragmas + "&_pragma=synchronous(FULL)"
	}
	connector, err := connect(dsn)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if path != ":memory:" {
		// A long-lived reader in a Python kernel must not block host commits.
		// SQLite can return the previous mode without an error on failure.
		var mode string
		if err := db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("enable WAL for state store: %w", err)
		}
		if !strings.EqualFold(mode, "wal") {
			_ = db.Close()
			return nil, fmt.Errorf("enable WAL for state store: SQLite returned %q", mode)
		}
	}
	s := &Store{db: db}
	tx, err := db.BeginTx(context.Background(), nil)
	if err == nil {
		_, err = tx.Exec(`
CREATE TABLE IF NOT EXISTS state (
    key TEXT PRIMARY KEY NOT NULL,
    value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS conversations (
    id TEXT PRIMARY KEY NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    role TEXT NOT NULL CHECK(role IN ('user','assistant','tool')),
    text TEXT NOT NULL,
    tool_call_id TEXT NOT NULL,
    tool_name TEXT NOT NULL,
    arguments TEXT NOT NULL,
    provider_data TEXT,
    images TEXT
);
CREATE INDEX IF NOT EXISTS messages_conversation_order ON messages(conversation_id, id);
CREATE INDEX IF NOT EXISTS messages_conversation_role ON messages(conversation_id, role, id);
CREATE TABLE IF NOT EXISTS runs (
    id TEXT PRIMARY KEY NOT NULL,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    status TEXT NOT NULL CHECK(status IN ('running','completed','failed','cancelled','interrupted')),
    input_key TEXT,
    final_message_id INTEGER REFERENCES messages(id)
);`)
		if err == nil {
			err = ensureConversationColumns(tx)
		}
		if err == nil {
			err = ensureMessageColumns(tx)
		}
		if err == nil {
			err = ensureRunColumns(tx)
		}
		if err == nil {
			_, err = tx.Exec(`CREATE TABLE IF NOT EXISTS run_inputs (
    input_key TEXT PRIMARY KEY NOT NULL,
    run_id TEXT NOT NULL REFERENCES runs(id)
);
INSERT OR IGNORE INTO run_inputs(input_key,run_id) SELECT input_key,id FROM runs WHERE input_key IS NOT NULL;`)
		}
		if err == nil {
			err = ensureRunInputs(tx)
		}
		if err == nil {
			_, err = tx.Exec(runEventsSchema)
		}
		if err == nil {
			err = ensureRunEventKinds(tx)
		}
		if err == nil {
			err = ensureArtifactsTable(tx)
		}
		if err == nil {
			err = ensureSummaries(tx)
		}
		if err == nil {
			_, err = tx.Exec(cliSessionsSchema)
		}
		if err == nil {
			err = ensureMemoryReads(tx, time.Now())
		}
		if err == nil {
			err = ensureVoiceSchema(tx)
		}
		if err == nil {
			err = ensurePendingTools(tx)
		}
		if err == nil {
			err = ensureResident(tx)
		}
		if err == nil {
			_, err = tx.Exec(residentActionsSchema)
		}
		if err == nil {
			err = ensureResidentChat(tx)
		}
		if err == nil {
			_, err = tx.Exec(residentInspectionSchema)
		}
		if err == nil {
			_, err = tx.Exec(remindersSchema)
		}
		if err == nil {
			err = ensureSeen(tx)
		}
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("initialize store: %w", err)
	}
	return s, nil
}

func ensureConversationColumns(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "conversations")
	if err != nil {
		return err
	}
	for _, column := range []struct{ name, definition string }{
		{"background_since", "INTEGER"},
		{"background_cleared_ns", "INTEGER"},
		{"pin_order", "INTEGER"},
	} {
		if !columns[column.name] {
			if _, err := tx.Exec("ALTER TABLE conversations ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

// Stores created before image support or provenance keep their history;
// legacy rows read as empty source and NULL time and run.
func ensureMessageColumns(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "messages")
	if err != nil {
		return err
	}
	for _, column := range []struct{ name, definition string }{
		{"images", "TEXT"},
		{"files", "TEXT"},
		{"audio", "TEXT"},
		{"source", "TEXT NOT NULL DEFAULT ''"},
		{"created_ns", "INTEGER"},
		{"run_id", "TEXT"},
	} {
		if !columns[column.name] {
			if _, err := tx.Exec("ALTER TABLE messages ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureRunColumns(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "runs")
	if err != nil {
		return err
	}
	if !columns["input_key"] {
		if _, err := tx.Exec("ALTER TABLE runs ADD COLUMN input_key TEXT"); err != nil {
			return err
		}
	}
	if !columns["final_message_id"] {
		if _, err := tx.Exec("ALTER TABLE runs ADD COLUMN final_message_id INTEGER REFERENCES messages(id)"); err != nil {
			return err
		}
	}
	// reply is the Resident delivery mode admitted with the run ('' for
	// ordinary runs); final_target_id is the input row its final answers, set
	// once when the run finishes. Message references carry no foreign key so
	// conversation purge keeps its delete order.
	for _, column := range []struct{ name, definition string }{
		{"started_ns", "INTEGER"},
		{"finished_ns", "INTEGER"},
		{"reply", "TEXT NOT NULL DEFAULT '' CHECK(reply IN ('','auto','manual'))"},
		{"input_message_id", "INTEGER"},
		{"final_target_id", "INTEGER"},
	} {
		if !columns[column.name] {
			if _, err := tx.Exec("ALTER TABLE runs ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS runs_input_key ON runs(input_key)")
	return err
}

// run_inputs.message_id is the history row of each keyed input.
func ensureRunInputs(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "run_inputs")
	if err != nil {
		return err
	}
	if !columns["message_id"] {
		if _, err = tx.Exec("ALTER TABLE run_inputs ADD COLUMN message_id INTEGER"); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`CREATE INDEX IF NOT EXISTS run_inputs_run ON run_inputs(run_id);
CREATE INDEX IF NOT EXISTS run_inputs_message ON run_inputs(message_id);`)
	return err
}

func tableColumns(tx *sql.Tx, table string) (map[string]bool, error) {
	rows, err := tx.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

// CompletedResponse reads the authoritative final history row. Missing inputs,
// noncompleted runs, and completed runs without a final message return false.
func (s *Store) CompletedResponse(ctx context.Context, inputKey string) (string, bool, error) {
	if inputKey == "" {
		return "", false, nil
	}
	var text string
	err := s.db.QueryRowContext(ctx, `SELECT m.text FROM run_inputs i JOIN runs r ON r.id=i.run_id JOIN messages m ON m.id=r.final_message_id WHERE i.input_key=? AND r.status='completed'`, inputKey).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("completed response: %w", err)
	}
	return text, true, nil
}

func (s *Store) Close() error {
	s.writer.Lock()
	defer s.writer.Unlock()
	return s.db.Close()
}

// NewID returns a new random ID, the form of every conversation ID.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Store) CreateConversation(ctx context.Context) (string, error) {
	id, err := NewID()
	if err != nil {
		return "", fmt.Errorf("conversation ID: %w", err)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	if _, err = s.db.ExecContext(ctx, "INSERT INTO conversations(id) VALUES (?)", id); err != nil {
		return "", fmt.Errorf("create conversation: %w", err)
	}
	return id, nil
}

func validMessage(m Message) error {
	if m.Images != nil && !json.Valid(m.Images) {
		return errors.New("store: images must be valid JSON")
	}
	if m.Audio != nil && !json.Valid(m.Audio) {
		return errors.New("store: audio must be valid JSON")
	}
	if m.Files != nil && !json.Valid(m.Files) {
		return errors.New("store: files must be valid JSON")
	}
	switch m.Role {
	case "user", "assistant", "tool":
		return nil
	}
	return fmt.Errorf("store: invalid message role %q", m.Role)
}

func conversationExists(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id string) error {
	var found string
	err := q.QueryRowContext(ctx, "SELECT id FROM conversations WHERE id = ?", id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("conversation %q: %w", id, ErrNotFound)
	}
	return err
}

// insertMessage stamps created_ns with the current time and returns the row ID.
func insertMessage(ctx context.Context, tx *sql.Tx, conversationID string, m Message) (int64, error) {
	var providerData, images, audio, files, runID any
	if m.Images != nil {
		images = string(m.Images)
	}
	if m.Audio != nil {
		audio = string(m.Audio)
	}
	if m.Files != nil {
		files = string(m.Files)
	}
	if m.ProviderData != nil {
		providerData = string(m.ProviderData)
	}
	if m.RunID != "" {
		runID = m.RunID
	}
	if err := putStatesTx(ctx, tx, m.States); err != nil {
		return 0, err
	}
	if m.Role == "user" && m.Source.Kind == "owner" && m.Source.Event == "" {
		note, err := takeReminderNote(ctx, tx, conversationID, m.Source.ReminderID)
		if err != nil {
			return 0, fmt.Errorf("reminder note: %w", err)
		}
		m.Source.ReminderNote = note
	}
	source := ""
	if m.Source != (Source{}) {
		data, err := json.Marshal(m.Source)
		if err != nil {
			return 0, err
		}
		source = string(data)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO messages(conversation_id,role,text,tool_call_id,tool_name,arguments,provider_data,images,audio,files,source,created_ns,run_id) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		conversationID, m.Role, m.Text, m.ToolCallID, m.ToolName, m.Arguments, providerData, images, audio, files, source, time.Now().UnixNano(), runID)
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

func (s *Store) Append(ctx context.Context, conversationID string, message Message) error {
	_, err := s.AppendBatch(ctx, conversationID, []Message{message})
	return err
}

// AppendBatch commits a whole provider completion in order before tool
// execution and returns the committed row IDs in input order.
func (s *Store) AppendBatch(ctx context.Context, conversationID string, messages []Message) ([]int64, error) {
	return s.AppendBatchStates(ctx, conversationID, messages, nil)
}

// AppendBatchStates is AppendBatch that also writes states in the same
// transaction, so a step's rows and the state it accepts commit together.
func (s *Store) AppendBatchStates(ctx context.Context, conversationID string, messages []Message, states map[string]json.RawMessage) ([]int64, error) {
	return s.AppendBatchWith(ctx, conversationID, messages, func([]int64) (map[string]json.RawMessage, error) { return states, nil })
}

// AppendBatchWith is AppendBatchStates for states that name the new rows:
// states receives their IDs inside the transaction.
func (s *Store) AppendBatchWith(ctx context.Context, conversationID string, messages []Message, states func(ids []int64) (map[string]json.RawMessage, error)) ([]int64, error) {
	for _, message := range messages {
		if err := validMessage(message); err != nil {
			return nil, err
		}
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("append messages: %w", err)
	}
	defer tx.Rollback()
	ids := make([]int64, 0, len(messages))
	err = conversationExists(ctx, tx, conversationID)
	if err == nil {
		for _, message := range messages {
			var id int64
			if id, err = insertMessage(ctx, tx, conversationID, message); err != nil {
				break
			}
			ids = append(ids, id)
		}
	}
	if err == nil {
		var values map[string]json.RawMessage
		if values, err = states(ids); err == nil {
			err = putStatesTx(ctx, tx, values)
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("append messages: %w", err)
	}
	return ids, nil
}

func (s *Store) Messages(ctx context.Context, conversationID string) ([]Message, error) {
	return s.MessagesFrom(ctx, conversationID, 0)
}

func (s *Store) StartRun(ctx context.Context, conversationID, input string) (string, error) {
	return s.StartRunWithImages(ctx, conversationID, input, nil)
}

// StartRunWithImages atomically commits user input, optional images, and running state.
func (s *Store) StartRunWithImages(ctx context.Context, conversationID, input string, images json.RawMessage) (string, error) {
	return s.StartRunWithInput(ctx, conversationID, input, images, "")
}

// StartRunWithInput admits a globally unique external input key without replay.
// On duplicate it returns the existing run ID and ErrInvalidState. Empty keys are uncorrelated.
func (s *Store) StartRunWithInput(ctx context.Context, conversationID, input string, images json.RawMessage, inputKey string) (string, error) {
	run, _, err := s.StartRunMessage(ctx, conversationID, Message{Role: "user", Text: input, Images: images}, inputKey)
	return run, err
}

// StartRunMessage is StartRunWithInput for a user row that carries a source.
// The row's RunID is set to the new run; messageID is the committed row.
func (s *Store) StartRunMessage(ctx context.Context, conversationID string, message Message, inputKey string) (run string, messageID int64, err error) {
	return s.startRun(ctx, conversationID, message, inputKey, 0, "")
}

// StartResidentRunMessage is StartRunMessage for the Resident: in the same
// transaction it requires the Resident to be On at epoch (else
// ErrResidentNotOn) and records the admitted delivery mode for the run.
func (s *Store) StartResidentRunMessage(ctx context.Context, conversationID string, message Message, inputKey string, epoch int64, autoReply bool) (run string, messageID int64, err error) {
	reply := "manual"
	if autoReply {
		reply = "auto"
	}
	return s.startRun(ctx, conversationID, message, inputKey, epoch, reply)
}

func (s *Store) startRun(ctx context.Context, conversationID string, message Message, inputKey string, epoch int64, reply string) (run string, messageID int64, err error) {
	if message.Role != "user" {
		return "", 0, errors.New("store: run input must be a user message")
	}
	if err := validMessage(message); err != nil {
		return "", 0, err
	}
	id, err := NewID()
	if err != nil {
		return "", 0, fmt.Errorf("run ID: %w", err)
	}
	message.RunID = id
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", 0, fmt.Errorf("start run: %w", err)
	}
	defer tx.Rollback()
	if err = conversationExists(ctx, tx, conversationID); err != nil {
		return "", 0, fmt.Errorf("start run: %w", err)
	}
	var key any
	if inputKey != "" {
		key = inputKey
		var existing string
		lookupErr := tx.QueryRowContext(ctx, "SELECT run_id FROM run_inputs WHERE input_key = ?", inputKey).Scan(&existing)
		if lookupErr == nil {
			return existing, 0, fmt.Errorf("input %q already admitted: %w", inputKey, ErrInvalidState)
		}
		if !errors.Is(lookupErr, sql.ErrNoRows) {
			return "", 0, fmt.Errorf("lookup input: %w", lookupErr)
		}
	}
	if reply != "" {
		var on bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=? AND mode=? AND epoch=?)", conversationID, ResidentOn, epoch).Scan(&on); err != nil {
			return "", 0, fmt.Errorf("start run: %w", err)
		}
		if !on {
			return "", 0, fmt.Errorf("start run at epoch %d: %w", epoch, ErrResidentNotOn)
		}
	}
	messageID, err = insertMessage(ctx, tx, conversationID, message)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO runs(id,conversation_id,status,input_key,started_ns,reply,input_message_id) VALUES (?,?,'running',?,?,?,?)", id, conversationID, key, time.Now().UnixNano(), reply, messageID)
	}
	if err == nil && inputKey != "" {
		_, err = tx.ExecContext(ctx, "INSERT INTO run_inputs(input_key,run_id,message_id) VALUES (?,?,?)", inputKey, id, messageID)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return "", 0, fmt.Errorf("start run: %w", err)
	}
	return id, messageID, nil
}

// AppendRunInput durably links a steering key and its user history row to an active run.
// Duplicate keys already in this run are harmless; keys owned by other runs are rejected.
func (s *Store) AppendRunInput(ctx context.Context, runID, inputKey, text string, images json.RawMessage) (bool, error) {
	id, err := s.AppendRunMessage(ctx, runID, inputKey, Message{Role: "user", Text: text, Images: images})
	return id > 0, err
}

// AppendRunMessage is AppendRunInput for a user row that carries a source.
// The row's RunID is set to runID. It returns the committed row ID, or 0 when
// the key was already admitted to this run.
func (s *Store) AppendRunMessage(ctx context.Context, runID, inputKey string, message Message) (int64, error) {
	if inputKey == "" {
		return 0, errors.New("store: steering requires input key")
	}
	if message.Role != "user" {
		return 0, errors.New("store: run input must be a user message")
	}
	message.RunID = runID
	if err := validMessage(message); err != nil {
		return 0, err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT run_id FROM run_inputs WHERE input_key=?", inputKey).Scan(&existing)
	if err == nil {
		if existing != runID {
			return 0, fmt.Errorf("input belongs to another run: %w", ErrInvalidState)
		}
		return 0, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	var conversationID, status string
	if err = tx.QueryRowContext(ctx, "SELECT conversation_id,status FROM runs WHERE id=?", runID).Scan(&conversationID, &status); err != nil {
		return 0, err
	}
	if status != "running" {
		return 0, ErrInvalidState
	}
	id, err := insertMessage(ctx, tx, conversationID, message)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO run_inputs(input_key,run_id,message_id) VALUES (?,?,?)", inputKey, runID, id)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Store) FinishRun(ctx context.Context, runID, status string, final *Message) error {
	_, err := s.FinishRunMessage(ctx, runID, status, final)
	return err
}

// FinishRunMessage is FinishRun that returns the committed row ID of the final
// message (0 without one). The final message is stored with the run ID.
func (s *Store) FinishRunMessage(ctx context.Context, runID, status string, final *Message) (int64, error) {
	return s.finishRun(ctx, runID, status, final, "", false, nil)
}

// CompleteRun completes a run with its final message and writes states in the
// same transaction; nothing is written when the run is not running. localReply
// records that an ordinary run's final answers in the local chat; a Resident
// run's audience follows from its inputs.
func (s *Store) CompleteRun(ctx context.Context, runID string, final Message, localReply bool, states map[string]json.RawMessage) (int64, error) {
	return s.finishRun(ctx, runID, "completed", &final, "", localReply, states)
}

// FailRun marks a running run failed and, in the same transaction, records
// failure, one of the Failure labels, as a host run event.
func (s *Store) FailRun(ctx context.Context, runID, failure string) error {
	if !KnownFailure(failure) {
		return fmt.Errorf("fail run: unknown failure label: %w", ErrInvalidState)
	}
	_, err := s.finishRun(ctx, runID, "failed", nil, failure, false, nil)
	return err
}

func (s *Store) finishRun(ctx context.Context, runID, status string, final *Message, failure string, localReply bool, states map[string]json.RawMessage) (int64, error) {
	switch status {
	case "completed", "failed", "cancelled", "interrupted":
	default:
		return 0, fmt.Errorf("finish run status %q: %w", status, ErrInvalidState)
	}
	if final != nil {
		if err := validMessage(*final); err != nil {
			return 0, err
		}
		if final.Role != "assistant" {
			return 0, errors.New("store: final message must be assistant")
		}
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("finish run: %w", err)
	}
	defer tx.Rollback()
	var conversationID, current, reply string
	err = tx.QueryRowContext(ctx, "SELECT conversation_id,status,reply FROM runs WHERE id = ?", runID).Scan(&conversationID, &current, &reply)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("run %q: %w", runID, ErrNotFound)
	}
	if err != nil {
		return 0, fmt.Errorf("finish run: %w", err)
	}
	if current != "running" {
		return 0, fmt.Errorf("run %q is %s: %w", runID, current, ErrInvalidState)
	}
	var finalID int64
	if final != nil {
		message := *final
		message.RunID = runID
		finalID, err = insertMessage(ctx, tx, conversationID, message)
	}
	now := time.Now().UnixNano()
	if err == nil && failure != "" {
		_, err = tx.ExecContext(ctx, `INSERT INTO run_events(run_id,conversation_id,kind,status,started_ns,finished_ns,detail) VALUES (?,?,'host','ok',?,?,?)`, runID, conversationID, now, now, FailurePrefix+failure)
	}
	var target ResidentInput
	if err == nil && reply == "auto" && status == "completed" && final != nil && strings.TrimSpace(final.Text) != "" {
		target, err = finalTarget(ctx, tx, runID)
	}
	if localReply && reply == "" {
		target.Audience = "local"
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "UPDATE runs SET status = ?,final_message_id = ?,finished_ns = ?,final_target_id = ?,final_audience = ? WHERE id = ?", status, sql.Null[int64]{V: finalID, Valid: final != nil}, now,
			sql.Null[int64]{V: target.MessageID, Valid: target.MessageID != 0}, target.Audience, runID)
	}
	if err == nil {
		err = putStatesTx(ctx, tx, states)
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return 0, fmt.Errorf("finish run: %w", err)
	}
	return finalID, nil
}

// RecoverInterrupted is a startup operation; callers must not run it alongside live execution.
func (s *Store) RecoverInterrupted(ctx context.Context) (int64, error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	result, err := s.db.ExecContext(ctx, "UPDATE runs SET status = 'interrupted' WHERE status = 'running'")
	if err != nil {
		return 0, fmt.Errorf("recover runs: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("recover runs: %w", err)
	}
	return count, nil
}

// GetState returns the stored JSON value, or nil, nil for an unknown key.
func (s *Store) GetState(ctx context.Context, key string) (json.RawMessage, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM state WHERE key = ?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	return json.RawMessage(value), nil
}

// PutState atomically replaces one JSON value. It does not merge fields.
func (s *Store) PutState(ctx context.Context, key string, value json.RawMessage) error {
	if key == "" {
		return errors.New("store: empty state key")
	}
	if !json.Valid(value) {
		return errors.New("store: state value is not valid JSON")
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value))
	if err != nil {
		return fmt.Errorf("write state: %w", err)
	}
	return nil
}

// ListConversations returns IDs in creation order, including empty
// conversations and those of subagents, which clients do not list, and
// excluding archives.
func (s *Store) ListConversations(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT id FROM conversations WHERE substr(id,1,?)<>? ORDER BY rowid", len(archivePrefix), archivePrefix)
	if err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list conversations: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list conversations: %w", err)
	}
	return ids, nil
}

type SearchHit struct {
	ConversationID string  `json:"conversationId"`
	Message        Message `json:"message"`
}

// Search finds literal substrings in message text using SQLite LIKE (ASCII case-insensitive) across all
// conversations, newest first. It does not search provider metadata or rank results.
// Archive rows are matched and returned as ArchiveBody.
// Limits must be between 1 and 100; empty queries are rejected.
func (s *Store) Search(ctx context.Context, query string, limit int) ([]SearchHit, error) {
	if query == "" {
		return nil, errors.New("store: empty search query")
	}
	if limit < 1 || limit > 100 {
		return nil, errors.New("store: search limit must be 1..100")
	}
	pattern := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(query) + "%"
	text := fmt.Sprintf("CASE WHEN substr(conversation_id,1,%d)='%s' THEN %s ELSE text END", len(archivePrefix), archivePrefix, archiveBody("text"))
	rows, err := s.db.QueryContext(ctx, `SELECT conversation_id,id,role,`+text+`,tool_call_id,tool_name,arguments,provider_data,images FROM messages WHERE `+text+` LIKE ? ESCAPE '\' ORDER BY id DESC LIMIT ?`, pattern, limit)
	if err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	defer rows.Close()
	hits := []SearchHit{}
	for rows.Next() {
		var hit SearchHit
		var data, images []byte
		m := &hit.Message
		if err := rows.Scan(&hit.ConversationID, &m.ID, &m.Role, &m.Text, &m.ToolCallID, &m.ToolName, &m.Arguments, &data, &images); err != nil {
			return nil, fmt.Errorf("search messages: %w", err)
		}
		m.ProviderData = json.RawMessage(data)
		m.Images = json.RawMessage(images)
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("search messages: %w", err)
	}
	return hits, nil
}

// RecentMessages reads only a bounded suffix and returns chronological order.
func (s *Store) RecentMessages(ctx context.Context, conversationID string, limit int) ([]Message, error) {
	if limit < 1 || limit > 50 {
		return nil, errors.New("message limit must be 1..50")
	}
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,role,text,tool_call_id,tool_name,arguments,provider_data,images FROM messages WHERE conversation_id=? ORDER BY id DESC LIMIT ?`, conversationID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var m Message
		var opaque, images []byte
		if err = rows.Scan(&m.ID, &m.Role, &m.Text, &m.ToolCallID, &m.ToolName, &m.Arguments, &opaque, &images); err != nil {
			return nil, err
		}
		m.ProviderData = json.RawMessage(opaque)
		m.Images = json.RawMessage(images)
		messages = append(messages, m)
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(messages)-1; left < right; left, right = left+1, right-1 {
		messages[left], messages[right] = messages[right], messages[left]
	}
	return messages, nil
}

// InputReceipt returns the canonical run state for an admitted input, including steering.
func (s *Store) InputReceipt(ctx context.Context, key string) (status, result string, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT r.status,COALESCE(m.text,'') FROM run_inputs i JOIN runs r ON r.id=i.run_id LEFT JOIN messages m ON m.id=r.final_message_id WHERE i.input_key=?`, key).Scan(&status, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return "unknown", "", nil
	}
	return status, result, err
}

// RunInputKey is the key that started the run holding the admitted input key:
// key itself, or another one when a run absorbed the input. It is "" when no
// run holds the input or its run started without a key.
func (s *Store) RunInputKey(ctx context.Context, key string) (string, error) {
	var primary string
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(r.input_key,'') FROM run_inputs i JOIN runs r ON r.id=i.run_id WHERE i.input_key=?`, key).Scan(&primary)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return primary, err
}

// resident_actions records explicit Resident replies and reactions: the
// decision to publish, keyed by the caller's idempotent ID. Transport state
// stays with the transport. Only Resident runs write rows, so there are no
// foreign keys to order against conversation purge.
const residentActionsSchema = `CREATE TABLE IF NOT EXISTS resident_actions (
    seq INTEGER PRIMARY KEY AUTOINCREMENT,
    id TEXT NOT NULL UNIQUE,
    conversation_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('message','reaction')),
    text TEXT NOT NULL,
    target_message_id INTEGER,
    input_key TEXT NOT NULL,
    audience TEXT NOT NULL CHECK(audience IN ('local','slack')),
    created_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS resident_actions_run ON resident_actions(run_id);
CREATE INDEX IF NOT EXISTS resident_actions_target ON resident_actions(target_message_id);
CREATE INDEX IF NOT EXISTS resident_actions_conversation ON resident_actions(conversation_id,seq);
CREATE TABLE IF NOT EXISTS resident_action_artifacts (
    action_seq INTEGER NOT NULL,
    position INTEGER NOT NULL,
    artifact_id INTEGER NOT NULL,
    PRIMARY KEY(action_seq, position)
);`

// ResidentAction is an explicit Resident reply (Kind message) or reaction
// (Kind reaction, Text the emoji name). TargetMessageID 0 with Audience local
// is a local message that answers no input. Artifacts are the ids of the
// published artifacts a local message shows, in order (ResidentActionByID
// and RecordResidentAction fill them).
type ResidentAction struct {
	Seq             int64   `json:"seq"`
	ID              string  `json:"id"`
	ConversationID  string  `json:"conversationId"`
	RunID           string  `json:"runId"`
	Kind            string  `json:"kind"`
	Text            string  `json:"text"`
	TargetMessageID int64   `json:"targetMessageId,omitempty"`
	InputKey        string  `json:"inputKey,omitempty"`
	Audience        string  `json:"audience"`
	CreatedNS       int64   `json:"createdNs"`
	Artifacts       []int64 `json:"artifacts,omitempty"`
}

// ResidentInput is a direct input row of a Resident run. Outcome is the run
// status while the run is not completed; for a completed run it is replied
// (the final or an explicit action was selected for it), silent (blank final)
// or unsent (final text not selected for it). Selected is not delivered.
type ResidentInput struct {
	MessageID int64  `json:"messageId"`
	InputKey  string `json:"inputKey,omitempty"`
	Audience  string `json:"audience"`
	Outcome   string `json:"outcome"`
}

// ResidentRunView is the durable delivery decision of one Resident run.
// FinalTargetID is the input its final was selected for at finish, 0 for none.
// Actions are those this run recorded; Answers are those of any run whose
// target is an input of this run.
type ResidentRunView struct {
	RunID          string           `json:"runId"`
	ConversationID string           `json:"conversationId"`
	Status         string           `json:"status"`
	Reply          string           `json:"reply"`
	FinalMessageID int64            `json:"finalMessageId,omitempty"`
	FinalTargetID  int64            `json:"finalTargetId,omitempty"`
	Inputs         []ResidentInput  `json:"inputs"`
	Actions        []ResidentAction `json:"actions"`
	Answers        []ResidentAction `json:"answers"`
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// directAudience reports the audience of an input row when it is a direct
// input: an owner message, or an allowed Slack peer message, carrying no host
// event, whose key agrees with its channel.
func directAudience(raw, inputKey string) (string, bool) {
	var source Source
	if raw == "" || json.Unmarshal([]byte(raw), &source) != nil || source.Event != "" {
		return "", false
	}
	slack := strings.HasPrefix(inputKey, "slack:")
	switch {
	case source.Kind == "owner" && source.Via == "slack" && source.Relation == "owner" && slack,
		source.Kind == "channel" && source.Via == "slack" && source.Relation == "peer" && slack:
		return "slack", true
	case source.Kind == "owner" && source.Via != "slack" && !slack:
		return "local", true
	}
	return "", false
}

// runInputs returns the direct inputs of run in history order.
func runInputs(ctx context.Context, q queryer, runID string) ([]ResidentInput, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.id,m.source,COALESCE(i.input_key,'') FROM messages m LEFT JOIN run_inputs i ON i.message_id=m.id
WHERE m.role='user' AND m.id IN (SELECT input_message_id FROM runs WHERE id=?1 UNION SELECT message_id FROM run_inputs WHERE run_id=?1) ORDER BY m.id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inputs []ResidentInput
	for rows.Next() {
		var in ResidentInput
		var source string
		if err = rows.Scan(&in.MessageID, &source, &in.InputKey); err != nil {
			return nil, err
		}
		if audience, ok := directAudience(source, in.InputKey); ok {
			in.Audience = audience
			inputs = append(inputs, in)
		}
	}
	return inputs, rows.Err()
}

// RunLocalInput reports whether run admitted a direct local owner input.
func (s *Store) RunLocalInput(ctx context.Context, runID string) (bool, error) {
	inputs, err := runInputs(ctx, s.db, runID)
	if err != nil {
		return false, fmt.Errorf("run local input: %w", err)
	}
	return slices.ContainsFunc(inputs, func(in ResidentInput) bool { return in.Audience == "local" }), nil
}

var errAmbiguousTarget = fmt.Errorf("resident run has more than one audience: %w", ErrInvalidState)

// runTarget is the newest direct input. A Slack input must be the only direct
// input of its run; anything else is ambiguous.
func runTarget(inputs []ResidentInput) (ResidentInput, error) {
	if len(inputs) == 0 {
		return ResidentInput{}, nil
	}
	for _, in := range inputs {
		if in.Audience == "slack" && len(inputs) > 1 {
			return ResidentInput{}, errAmbiguousTarget
		}
	}
	return inputs[len(inputs)-1], nil
}

// finalTarget selects the input an auto final answers: the run's unambiguous
// target, unless an explicit action already answered it.
func finalTarget(ctx context.Context, tx *sql.Tx, runID string) (ResidentInput, error) {
	inputs, err := runInputs(ctx, tx, runID)
	if err != nil {
		return ResidentInput{}, err
	}
	target, err := runTarget(inputs)
	if errors.Is(err, errAmbiguousTarget) || target.MessageID == 0 {
		return ResidentInput{}, nil
	}
	if err != nil {
		return ResidentInput{}, err
	}
	var answered bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident_actions WHERE target_message_id=?)", target.MessageID).Scan(&answered); err != nil || answered {
		return ResidentInput{}, err
	}
	return target, nil
}

// ResidentFinalPost is CompletedResponse for a transport that must also know
// whether to publish: ordinary runs post every completed final; a Resident run
// posts only when its final was selected at finish for exactly this Slack
// input. text is empty when post is false for a Resident run.
func (s *Store) ResidentFinalPost(ctx context.Context, inputKey string) (text string, post bool, completed bool, err error) {
	if inputKey == "" {
		return "", false, false, nil
	}
	var status, reply, final string
	var hasFinal bool
	var target, input sql.Null[int64]
	err = s.db.QueryRowContext(ctx, `SELECT r.status,r.reply,COALESCE(m.text,''),m.id IS NOT NULL,r.final_target_id,i.message_id FROM run_inputs i JOIN runs r ON r.id=i.run_id LEFT JOIN messages m ON m.id=r.final_message_id WHERE i.input_key=?`, inputKey).
		Scan(&status, &reply, &final, &hasFinal, &target, &input)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("final post: %w", err)
	}
	completed = status == "completed" && hasFinal
	if reply == "" {
		return final, completed, completed, nil
	}
	if completed && target.Valid && input.Valid && target.V == input.V && strings.HasPrefix(inputKey, "slack:") {
		return final, true, true, nil
	}
	return "", false, completed, nil
}

// ResidentFailureNotice reports whether the Resident run admitted for the Slack
// input inputKey owes it the host failure notice: the run was admitted auto,
// failed, has that input as its only direct target and recorded no action for
// it. Manual, cancelled, interrupted and unadmitted inputs owe nothing.
func (s *Store) ResidentFailureNotice(ctx context.Context, inputKey string) (bool, error) {
	if !strings.HasPrefix(inputKey, "slack:") {
		return false, nil
	}
	var runID, status, reply string
	var input sql.Null[int64]
	err := s.db.QueryRowContext(ctx, `SELECT r.id,r.status,r.reply,i.message_id FROM run_inputs i JOIN runs r ON r.id=i.run_id WHERE i.input_key=?`, inputKey).Scan(&runID, &status, &reply, &input)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (status != "failed" || reply != "auto" || !input.Valid) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("failure notice: %w", err)
	}
	inputs, err := runInputs(ctx, s.db, runID)
	if err != nil {
		return false, fmt.Errorf("failure notice: %w", err)
	}
	target, err := runTarget(inputs)
	if errors.Is(err, errAmbiguousTarget) || target.MessageID != input.V {
		return false, nil
	}
	var acted bool
	if err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident_actions WHERE run_id=? OR target_message_id=?)", runID, input.V).Scan(&acted); err != nil {
		return false, fmt.Errorf("failure notice: %w", err)
	}
	return !acted, nil
}

// RecordResidentAction durably decides an explicit action of the running
// Resident run a.RunID while the Resident is On. Target 0 means the run's
// target; a run without one may only send a local message. Otherwise the
// target must be a direct input row of the same conversation. Artifacts, only
// on a local message, must be live published images or videos of the same
// conversation. Repeating an ID with the same run, kind, text, artifacts and
// (when given) target returns the stored action with created false, also
// after its artifacts were evicted; any other repeat is refused.
func (s *Store) RecordResidentAction(ctx context.Context, a ResidentAction) (ResidentAction, bool, error) {
	switch {
	case a.ID == "" || a.RunID == "":
		return ResidentAction{}, false, fmt.Errorf("resident action: ID and run required: %w", ErrInvalidState)
	case a.Kind == "message" && strings.TrimSpace(a.Text) == "":
		return ResidentAction{}, false, fmt.Errorf("resident action: empty message: %w", ErrInvalidState)
	case a.Kind == "reaction" && (a.Text == "" || strings.ContainsFunc(a.Text, unicode.IsSpace)):
		return ResidentAction{}, false, fmt.Errorf("resident action: invalid reaction: %w", ErrInvalidState)
	case a.Kind != "message" && a.Kind != "reaction":
		return ResidentAction{}, false, fmt.Errorf("resident action: kind %q: %w", a.Kind, ErrInvalidState)
	case a.Kind == "reaction" && len(a.Artifacts) > 0:
		return ResidentAction{}, false, fmt.Errorf("resident action: a reaction carries no artifacts: %w", ErrInvalidState)
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
	}
	defer tx.Rollback()
	stored, err := scanActions(tx.QueryContext(ctx, residentActionColumns+" WHERE id=?", a.ID))
	if err != nil {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
	}
	if len(stored) == 1 {
		old := stored[0]
		if old.Artifacts, err = artifactIDs(ctx, tx, old.Seq); err != nil {
			return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
		}
		if old.RunID != a.RunID || old.Kind != a.Kind || old.Text != a.Text || !slices.Equal(old.Artifacts, a.Artifacts) || a.TargetMessageID != 0 && a.TargetMessageID != old.TargetMessageID {
			return ResidentAction{}, false, fmt.Errorf("resident action %q already recorded differently: %w", a.ID, ErrInvalidState)
		}
		return old, false, nil
	}
	var status, reply string
	err = tx.QueryRowContext(ctx, "SELECT conversation_id,status,reply FROM runs WHERE id=?", a.RunID).Scan(&a.ConversationID, &status, &reply)
	if errors.Is(err, sql.ErrNoRows) {
		return ResidentAction{}, false, fmt.Errorf("resident action run %q: %w", a.RunID, ErrNotFound)
	}
	if err != nil {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
	}
	if reply == "" || status != "running" {
		return ResidentAction{}, false, fmt.Errorf("resident action: run is not a running Resident run: %w", ErrInvalidState)
	}
	var on bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=? AND mode=?)", a.ConversationID, ResidentOn).Scan(&on); err != nil {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
	}
	if !on {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", ErrResidentNotOn)
	}
	var target ResidentInput
	if a.TargetMessageID == 0 {
		inputs, err := runInputs(ctx, tx, a.RunID)
		if err == nil {
			target, err = runTarget(inputs)
		}
		if err != nil {
			return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
		}
		if target.MessageID == 0 {
			if a.Kind == "reaction" {
				return ResidentAction{}, false, fmt.Errorf("resident action: a reaction needs an input to react to: %w", ErrInvalidState)
			}
			target.Audience = "local"
		}
	} else if target, err = targetInput(ctx, tx, a.ConversationID, a.TargetMessageID); err != nil {
		return ResidentAction{}, false, err
	}
	if len(a.Artifacts) > 0 {
		if target.Audience == "slack" {
			return ResidentAction{}, false, fmt.Errorf("resident.reply: artifacts play only in the local Chat; Slack replies carry text only: %w", ErrInvalidState)
		}
		if err = actionArtifactsLive(ctx, tx, a.ConversationID, a.Artifacts); err != nil {
			return ResidentAction{}, false, err
		}
	}
	a.TargetMessageID, a.InputKey, a.Audience, a.CreatedNS = target.MessageID, target.InputKey, target.Audience, time.Now().UnixNano()
	result, err := tx.ExecContext(ctx, "INSERT INTO resident_actions(id,conversation_id,run_id,kind,text,target_message_id,input_key,audience,created_ns) VALUES (?,?,?,?,?,?,?,?,?)",
		a.ID, a.ConversationID, a.RunID, a.Kind, a.Text, sql.Null[int64]{V: a.TargetMessageID, Valid: a.TargetMessageID != 0}, a.InputKey, a.Audience, a.CreatedNS)
	if err == nil {
		a.Seq, err = result.LastInsertId()
	}
	for i := 0; err == nil && i < len(a.Artifacts); i++ {
		_, err = tx.ExecContext(ctx, "INSERT INTO resident_action_artifacts(action_seq,position,artifact_id) VALUES (?,?,?)", a.Seq, i, a.Artifacts[i])
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return ResidentAction{}, false, fmt.Errorf("resident action: %w", err)
	}
	return a, true, nil
}

// targetInput resolves an explicit target: a direct input row of conversation
// linked to a run, as its run admitted it.
func targetInput(ctx context.Context, tx *sql.Tx, conversationID string, messageID int64) (ResidentInput, error) {
	var source, key string
	var linked bool
	err := tx.QueryRowContext(ctx, `SELECT m.source,COALESCE(i.input_key,''),i.message_id IS NOT NULL OR EXISTS(SELECT 1 FROM runs r WHERE r.id=m.run_id AND r.input_message_id=m.id)
FROM messages m LEFT JOIN run_inputs i ON i.message_id=m.id WHERE m.id=? AND m.conversation_id=? AND m.role='user'`, messageID, conversationID).Scan(&source, &key, &linked)
	if errors.Is(err, sql.ErrNoRows) {
		return ResidentInput{}, fmt.Errorf("resident action: message %d is not an input of this conversation: %w", messageID, ErrInvalidState)
	}
	if err != nil {
		return ResidentInput{}, fmt.Errorf("resident action: %w", err)
	}
	audience, direct := directAudience(source, key)
	if !linked || !direct {
		return ResidentInput{}, fmt.Errorf("resident action: message %d is not a direct input: %w", messageID, ErrInvalidState)
	}
	return ResidentInput{MessageID: messageID, InputKey: key, Audience: audience}, nil
}

// actionArtifactsLive checks that each id is a live published image or video
// of conversation.
func actionArtifactsLive(ctx context.Context, tx *sql.Tx, conversationID string, ids []int64) error {
	for _, id := range ids {
		var conversation, mime string
		var evicted bool
		err := tx.QueryRowContext(ctx, "SELECT conversation_id,mime,evicted FROM artifacts WHERE id=?", id).Scan(&conversation, &mime, &evicted)
		switch {
		case errors.Is(err, sql.ErrNoRows) || err == nil && conversation != conversationID:
			return fmt.Errorf("resident.reply: artifact %d is not published in this conversation: %w", id, ErrInvalidState)
		case err != nil:
			return fmt.Errorf("resident action: %w", err)
		case evicted:
			return fmt.Errorf("resident.reply: artifact %d was evicted: %w", id, ErrInvalidState)
		case !strings.HasPrefix(mime, "video/") && (!strings.HasPrefix(mime, "image/") || mime == "image/svg+xml"):
			return fmt.Errorf("resident.reply: artifact %d is %s, not a video or image: %w", id, mime, ErrInvalidState)
		}
	}
	return nil
}

// artifactIDs returns the artifact ids of action seq in order.
func artifactIDs(ctx context.Context, q queryer, seq int64) ([]int64, error) {
	rows, err := q.QueryContext(ctx, "SELECT artifact_id FROM resident_action_artifacts WHERE action_seq=? ORDER BY position", seq)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// actionArtifacts returns the artifacts of action seq in order, evicted
// included.
func (s *Store) actionArtifacts(ctx context.Context, seq int64) ([]Artifact, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+artifactColumns+" FROM resident_action_artifacts JOIN artifacts ON id=artifact_id WHERE action_seq=? ORDER BY position", seq)
	if err != nil {
		return nil, fmt.Errorf("resident action artifacts: %w", err)
	}
	defer rows.Close()
	var out []Artifact
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, fmt.Errorf("resident action artifacts: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ResidentActionByID reads action id of conversation with its artifact ids;
// ErrNotFound when the conversation has no such action.
func (s *Store) ResidentActionByID(ctx context.Context, conversationID, id string) (ResidentAction, error) {
	actions, err := scanActions(s.db.QueryContext(ctx, residentActionColumns+" WHERE id=? AND conversation_id=?", id, conversationID))
	if err == nil && len(actions) == 1 {
		actions[0].Artifacts, err = artifactIDs(ctx, s.db, actions[0].Seq)
	}
	if err != nil {
		return ResidentAction{}, fmt.Errorf("resident action: %w", err)
	}
	if len(actions) == 0 {
		return ResidentAction{}, fmt.Errorf("resident action %q: %w", id, ErrNotFound)
	}
	return actions[0], nil
}

const residentActionColumns = "SELECT seq,id,conversation_id,run_id,kind,text,COALESCE(target_message_id,0),input_key,audience,created_ns FROM resident_actions"

func scanActions(rows *sql.Rows, err error) ([]ResidentAction, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	actions := []ResidentAction{}
	for rows.Next() {
		var a ResidentAction
		if err = rows.Scan(&a.Seq, &a.ID, &a.ConversationID, &a.RunID, &a.Kind, &a.Text, &a.TargetMessageID, &a.InputKey, &a.Audience, &a.CreatedNS); err != nil {
			return nil, err
		}
		actions = append(actions, a)
	}
	return actions, rows.Err()
}

// ResidentActions pages the actions of a conversation after seq, oldest first.
func (s *Store) ResidentActions(ctx context.Context, conversationID string, afterSeq int64, limit int) ([]ResidentAction, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("store: action limit must be 1..100")
	}
	actions, err := scanActions(s.db.QueryContext(ctx, residentActionColumns+" WHERE conversation_id=? AND seq>? ORDER BY seq LIMIT ?", conversationID, afterSeq, limit))
	if err != nil {
		return nil, fmt.Errorf("resident actions: %w", err)
	}
	return actions, nil
}

// ResidentRun reads the delivery decision of Resident run runID; ErrNotFound
// for a missing or ordinary run.
func (s *Store) ResidentRun(ctx context.Context, runID string) (ResidentRunView, error) {
	v := ResidentRunView{RunID: runID}
	var final, target sql.Null[int64]
	var finalText string
	err := s.db.QueryRowContext(ctx, "SELECT r.conversation_id,r.status,r.reply,r.final_message_id,r.final_target_id,COALESCE(m.text,'') FROM runs r LEFT JOIN messages m ON m.id=r.final_message_id WHERE r.id=? AND r.reply<>''", runID).
		Scan(&v.ConversationID, &v.Status, &v.Reply, &final, &target, &finalText)
	if errors.Is(err, sql.ErrNoRows) {
		return ResidentRunView{}, fmt.Errorf("resident run %q: %w", runID, ErrNotFound)
	}
	if err != nil {
		return ResidentRunView{}, fmt.Errorf("resident run: %w", err)
	}
	v.FinalMessageID, v.FinalTargetID = final.V, target.V
	if v.Inputs, err = runInputs(ctx, s.db, runID); err == nil {
		v.Actions, err = scanActions(s.db.QueryContext(ctx, residentActionColumns+" WHERE run_id=? ORDER BY seq", runID))
	}
	if err == nil {
		v.Answers, err = scanActions(s.db.QueryContext(ctx, residentActionColumns+" WHERE target_message_id IN (SELECT input_message_id FROM runs WHERE id=?1 UNION SELECT message_id FROM run_inputs WHERE run_id=?1) ORDER BY seq", runID))
	}
	if err != nil {
		return ResidentRunView{}, fmt.Errorf("resident run: %w", err)
	}
	// One final answers all inputs of its run: a Slack target is its run's
	// only direct input, and local inputs share the local chat.
	answered := map[int64]bool{}
	for _, in := range v.Inputs {
		answered[in.MessageID] = v.FinalTargetID != 0
	}
	for _, a := range v.Answers {
		answered[a.TargetMessageID] = true
	}
	for i := range v.Inputs {
		in := &v.Inputs[i]
		switch {
		case v.Status != "completed":
			in.Outcome = v.Status
		case answered[in.MessageID]:
			in.Outcome = "replied"
		case strings.TrimSpace(finalText) == "":
			in.Outcome = "silent"
		default:
			in.Outcome = "unsent"
		}
	}
	return v, nil
}
