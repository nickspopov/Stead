package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// run_events holds timing metadata only: never prompt, model or tool text.
// ON DELETE CASCADE lets conversation purge, including by older binaries, remove it.
const runEventsSchema = `CREATE TABLE IF NOT EXISTS run_events (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id TEXT NOT NULL REFERENCES runs(id) ON DELETE CASCADE,
    conversation_id TEXT NOT NULL,
    kind TEXT NOT NULL CHECK(kind IN ('model','tool','host')),
    status TEXT NOT NULL CHECK(status IN ('ok','error','cancelled')),
    started_ns INTEGER NOT NULL,
    finished_ns INTEGER NOT NULL,
    detail TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS run_events_run ON run_events(run_id, id);
CREATE INDEX IF NOT EXISTS run_events_conversation ON run_events(conversation_id, id);`

// ensureRunEventKinds widens the kind check on tables created by V2.3, which
// did not allow host-phase events. The rebuild keeps every existing row.
func ensureRunEventKinds(tx *sql.Tx) error {
	var sql string
	err := tx.QueryRow(`SELECT sql FROM sqlite_master WHERE type='table' AND name='run_events'`).Scan(&sql)
	if err != nil || strings.Contains(sql, "'host'") {
		return err
	}
	_, err = tx.Exec(`ALTER TABLE run_events RENAME TO run_events_old;
` + runEventsSchema + `
INSERT INTO run_events(id,run_id,conversation_id,kind,status,started_ns,finished_ns,detail) SELECT id,run_id,conversation_id,kind,status,started_ns,finished_ns,detail FROM run_events_old;
DROP TABLE run_events_old;`)
	return err
}

// RunEvent is one completed provider call, Python tool call or host phase.
type RunEvent struct {
	RunID          string `json:"runId"`
	ConversationID string `json:"conversationId"`
	Kind           string `json:"kind"`
	Status         string `json:"status"`
	StartedNS      int64  `json:"startedNs"`
	FinishedNS     int64  `json:"finishedNs"`
	Detail         string `json:"detail"`
}

// RunTiming aggregates one run. StartedNS/FinishedNS come from the run row, or
// from its first/last event for runs recorded before run timestamps existed.
// Zero means unknown.
type RunTiming struct {
	RunID      string `json:"runId"`
	Status     string `json:"status"`
	InputKey   string `json:"inputKey,omitempty"`
	StartedNS  int64  `json:"startedNs"`
	FinishedNS int64  `json:"finishedNs"`
	ModelCalls int    `json:"modelCalls"`
	ModelNS    int64  `json:"modelNs"`
	ToolCalls  int    `json:"toolCalls"`
	ToolNS     int64  `json:"toolNs"`
	Failed     int    `json:"failedCalls"`
}

func (s *Store) RecordRunEvent(ctx context.Context, event RunEvent) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	_, err := s.db.ExecContext(ctx, `INSERT INTO run_events(run_id,conversation_id,kind,status,started_ns,finished_ns,detail) VALUES (?,?,?,?,?,?,?)`,
		event.RunID, event.ConversationID, event.Kind, event.Status, event.StartedNS, event.FinishedNS, event.Detail)
	if err != nil {
		return fmt.Errorf("record run event: %w", err)
	}
	return nil
}

// RunEvents returns one run's events in recording order.
func (s *Store) RunEvents(ctx context.Context, runID string) ([]RunEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id,conversation_id,kind,status,started_ns,finished_ns,detail FROM run_events WHERE run_id=? ORDER BY id`, runID)
	if err != nil {
		return nil, fmt.Errorf("read run events: %w", err)
	}
	defer rows.Close()
	events := []RunEvent{}
	for rows.Next() {
		var e RunEvent
		if err := rows.Scan(&e.RunID, &e.ConversationID, &e.Kind, &e.Status, &e.StartedNS, &e.FinishedNS, &e.Detail); err != nil {
			return nil, fmt.Errorf("read run events: %w", err)
		}
		events = append(events, e)
	}
	return events, rows.Err()
}

// ErrNoRunTimings means the store was never opened by a binary that records timings.
var ErrNoRunTimings = errors.New("store: run timing table missing")

// RecentRuns returns the newest admitted runs of a conversation, newest first.
func (s *Store) RecentRuns(ctx context.Context, conversationID string, limit int) ([]RunTiming, error) {
	if limit < 1 || limit > 100 {
		return nil, errors.New("store: run limit must be 1..100")
	}
	var tables int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='run_events'`).Scan(&tables); err != nil {
		return nil, fmt.Errorf("read run timings: %w", err)
	}
	if tables == 0 {
		return nil, ErrNoRunTimings
	}
	if err := conversationExists(ctx, s.db, conversationID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.status,COALESCE(r.input_key,''),
    COALESCE(r.started_ns,MIN(e.started_ns),0),COALESCE(r.finished_ns,MAX(e.finished_ns),0),
    COALESCE(SUM(e.kind='model'),0),COALESCE(SUM(CASE WHEN e.kind='model' THEN e.finished_ns-e.started_ns END),0),
    COALESCE(SUM(e.kind='tool'),0),COALESCE(SUM(CASE WHEN e.kind='tool' THEN e.finished_ns-e.started_ns END),0),
    COALESCE(SUM(e.status<>'ok'),0)
FROM (SELECT rowid AS ord,id,status,input_key,started_ns,finished_ns FROM runs WHERE conversation_id=? ORDER BY rowid DESC LIMIT ?) r
LEFT JOIN run_events e ON e.run_id=r.id
GROUP BY r.ord ORDER BY r.ord DESC`, conversationID, limit)
	if err != nil {
		return nil, fmt.Errorf("read run timings: %w", err)
	}
	defer rows.Close()
	runs := []RunTiming{}
	for rows.Next() {
		var t RunTiming
		if err := rows.Scan(&t.RunID, &t.Status, &t.InputKey, &t.StartedNS, &t.FinishedNS, &t.ModelCalls, &t.ModelNS, &t.ToolCalls, &t.ToolNS, &t.Failed); err != nil {
			return nil, fmt.Errorf("read run timings: %w", err)
		}
		runs = append(runs, t)
	}
	return runs, rows.Err()
}

// HostStopPrefix starts the detail of the host run event recorded when the host
// stopped a run (step limit, goal pause); the rest is the owner-facing note.
const HostStopPrefix = "host-stop: "

// HostStopNote returns the host stop note of the run behind inputKey, or "".
func (s *Store) HostStopNote(ctx context.Context, inputKey string) (string, error) {
	return s.hostNote(ctx, inputKey, HostStopPrefix)
}

// FailurePrefix starts the detail of the host run event FailRun records; the
// rest is one of the Failure labels.
const FailurePrefix = "failure: "

// Failure labels name, as "<stage>/<class>", where a failed run stopped. The
// set is closed: FailRun records only these and consumers render nothing else.
const (
	FailureModelProvider     = "model/provider"
	FailureModelSignIn       = "model/sign-in"
	FailureModelLimit        = "model/limit"
	FailureModelRefusal      = "model/refusal"
	FailureModelTimeout      = "model/first-output-timeout"
	FailureContextCompaction = "context/compaction"
	FailureContextSummary    = "context/summary"
	FailureContextMedia      = "context/media-size"
	FailureKernelStart       = "tool/kernel-start"
	FailureExecute           = "tool/execute"
	FailureCheckpointSave    = "tool/checkpoint-save"
	FailureCheckpointEncode  = "tool/checkpoint-encode"
	FailureCheckpointStore   = "tool/checkpoint-store"
	FailureHostTimeout       = "host/timeout"
	FailureHostInstructions  = "host/instructions"
	FailureHostInternal      = "host/internal"
)

// KnownFailure reports whether label is one of the Failure labels.
func KnownFailure(label string) bool {
	switch label {
	case FailureModelProvider, FailureModelSignIn, FailureModelLimit, FailureModelRefusal, FailureModelTimeout, FailureContextCompaction, FailureContextSummary, FailureContextMedia, FailureKernelStart, FailureExecute,
		FailureCheckpointSave, FailureCheckpointEncode, FailureCheckpointStore, FailureHostTimeout, FailureHostInstructions, FailureHostInternal:
		return true
	}
	return false
}

// FailureNote returns the failure label of the failed run behind inputKey, or "".
func (s *Store) FailureNote(ctx context.Context, inputKey string) (string, error) {
	return s.hostNote(ctx, inputKey, FailurePrefix)
}

func (s *Store) hostNote(ctx context.Context, inputKey, prefix string) (string, error) {
	var detail string
	err := s.db.QueryRowContext(ctx, `SELECT e.detail FROM run_inputs i JOIN run_events e ON e.run_id=i.run_id WHERE i.input_key=? AND e.kind='host' AND substr(e.detail,1,?)=? ORDER BY e.id DESC LIMIT 1`, inputKey, len(prefix), prefix).Scan(&detail)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return strings.TrimPrefix(detail, prefix), err
}
