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
	"strings"
	"sync"
	"time"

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
	var dsn string
	if path == ":memory:" {
		dsn = "file::memory:?mode=memory"
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, fmt.Errorf("store path: %w", err)
		}
		dsn = (&url.URL{Scheme: "file", Path: absolute}).String() + "?"
	}
	if path == ":memory:" {
		dsn += "&"
	}
	dsn += "_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	connector, err := connect(dsn)
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	db := sql.OpenDB(connector)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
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
			_, err = tx.Exec(runEventsSchema)
		}
		if err == nil {
			err = ensureRunEventKinds(tx)
		}
		if err == nil {
			err = ensureArtifactsTable(tx)
		}
		if err == nil {
			_, err = tx.Exec(summariesSchema)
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

// Stores created before image support or provenance keep their history;
// legacy rows read as empty source and NULL time and run.
func ensureMessageColumns(tx *sql.Tx) error {
	rows, err := tx.Query("PRAGMA table_info(messages)")
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	err = rows.Err()
	rows.Close()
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
	rows, err := tx.Query("PRAGMA table_info(runs)")
	if err != nil {
		return err
	}
	columns := map[string]bool{}
	for rows.Next() {
		var cid, notNull, pk int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			rows.Close()
			return err
		}
		columns[name] = true
	}
	err = rows.Err()
	rows.Close()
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
	for _, column := range []string{"started_ns", "finished_ns"} {
		if !columns[column] {
			if _, err := tx.Exec("ALTER TABLE runs ADD COLUMN " + column + " INTEGER"); err != nil {
				return err
			}
		}
	}
	_, err = tx.Exec("CREATE UNIQUE INDEX IF NOT EXISTS runs_input_key ON runs(input_key)")
	return err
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

func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func (s *Store) CreateConversation(ctx context.Context) (string, error) {
	id, err := newID()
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
		err = tx.Commit()
	}
	if err != nil {
		return nil, fmt.Errorf("append messages: %w", err)
	}
	return ids, nil
}

func (s *Store) Messages(ctx context.Context, conversationID string) ([]Message, error) {
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,role,text,tool_call_id,tool_name,arguments,provider_data,images,audio,source FROM messages WHERE conversation_id = ? ORDER BY id`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	defer rows.Close()
	messages := []Message{}
	for rows.Next() {
		var m Message
		var providerData, images, audio []byte
		var source string
		if err := rows.Scan(&m.ID, &m.Role, &m.Text, &m.ToolCallID, &m.ToolName, &m.Arguments, &providerData, &images, &audio, &source); err != nil {
			return nil, fmt.Errorf("read messages: %w", err)
		}
		if source != "" {
			if err := json.Unmarshal([]byte(source), &m.Source); err != nil {
				return nil, fmt.Errorf("read messages: message %d source: %w", m.ID, err)
			}
		}
		m.ProviderData = json.RawMessage(providerData)
		m.Images = json.RawMessage(images)
		m.Audio = json.RawMessage(audio)
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read messages: %w", err)
	}
	return messages, nil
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
	if message.Role != "user" {
		return "", 0, errors.New("store: run input must be a user message")
	}
	if err := validMessage(message); err != nil {
		return "", 0, err
	}
	id, err := newID()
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
	messageID, err = insertMessage(ctx, tx, conversationID, message)
	if err == nil {
		_, err = tx.ExecContext(ctx, "INSERT INTO runs(id,conversation_id,status,input_key,started_ns) VALUES (?,?,'running',?,?)", id, conversationID, key, time.Now().UnixNano())
	}
	if err == nil && inputKey != "" {
		_, err = tx.ExecContext(ctx, "INSERT INTO run_inputs(input_key,run_id) VALUES (?,?)", inputKey, id)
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
		_, err = tx.ExecContext(ctx, "INSERT INTO run_inputs(input_key,run_id) VALUES (?,?)", inputKey, runID)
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
	return s.finishRun(ctx, runID, status, final, "")
}

// FailRun marks a running run failed and, in the same transaction, records
// failure, one of the Failure labels, as a host run event.
func (s *Store) FailRun(ctx context.Context, runID, failure string) error {
	if !KnownFailure(failure) {
		return fmt.Errorf("fail run: unknown failure label: %w", ErrInvalidState)
	}
	_, err := s.finishRun(ctx, runID, "failed", nil, failure)
	return err
}

func (s *Store) finishRun(ctx context.Context, runID, status string, final *Message, failure string) (int64, error) {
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
	var conversationID, current string
	err = tx.QueryRowContext(ctx, "SELECT conversation_id,status FROM runs WHERE id = ?", runID).Scan(&conversationID, &current)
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
	if err == nil {
		_, err = tx.ExecContext(ctx, "UPDATE runs SET status = ?,final_message_id = ?,finished_ns = ? WHERE id = ?", status, sql.Null[int64]{V: finalID, Valid: final != nil}, now, runID)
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
// conversations and excluding archives.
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
