package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"
)

// resident holds at most one row: the store's Resident conversation, its
// lifecycle mode and epoch, and its settings. The default foreign key action
// refuses to delete that conversation.
const residentSchema = `CREATE TABLE IF NOT EXISTS resident (
    singleton INTEGER PRIMARY KEY NOT NULL CHECK(singleton=1),
    conversation_id TEXT NOT NULL UNIQUE REFERENCES conversations(id)
);`

const (
	ResidentOn       = "on"
	ResidentStopping = "stopping"
	ResidentOff      = "off"
)

const maxResidentPromptBytes = 64 * 1024

// MaxFoldTargetTokens bounds ResidentSettings.FoldTargetTokens.
const MaxFoldTargetTokens = 16000

// MaxResidentVoiceInstructionsBytes bounds ResidentSettings.VoiceInstructions.
const MaxResidentVoiceInstructionsBytes = 8192

// Prewarm bounds: requests per UTC day, and idle minutes within a one-hour cache lifetime.
const (
	MaxPrewarmDailyLimit = 36
	MinPrewarmMinutes    = 40
	MaxPrewarmMinutes    = 50
)

// ResidentInstructions selects the generated working notes shown to the Resident.
type ResidentInstructions struct {
	Communication  bool `json:"communication"`
	Folding        bool `json:"folding"`
	Recall         bool `json:"recall"`
	Memory         bool `json:"memory"`
	Heartbeat      bool `json:"heartbeat"`
	SelfManagement bool `json:"selfManagement"`
}

// ResidentSlack controls only incoming owner messages, not permission to send.
type ResidentSlack struct {
	DM       bool `json:"dm"`
	Mentions bool `json:"mentions"`
}

type ResidentSettings struct {
	Slack         ResidentSlack `json:"slack"`
	AutoReply     bool          `json:"autoReply"`
	Prompt        string        `json:"prompt"`
	Agreement     bool          `json:"agreement"`
	BudgetTokens  int           `json:"budgetTokens"`
	TailTokens    int           `json:"tailTokens"`
	SegmentTokens int           `json:"segmentTokens"`
	FoldTokens    int           `json:"foldTokens"`
	// FoldTargetTokens is the token goal of one fold; 0 means FoldTokens caps
	// folds instead. It is stored in its own column, never in the settings
	// JSON, so decoders that predate it still read that JSON.
	FoldTargetTokens int `json:"foldTargetTokens,omitempty"`
	// MergeFanIn is how many records of one level merge into one of the next;
	// 0 means the default 4.
	MergeFanIn   int                  `json:"mergeFanIn,omitempty"`
	Instructions ResidentInstructions `json:"instructions"`
	// PrewarmDailyLimit is the owner's grant of cache maintenance requests per
	// UTC day; only the owner sets it. PrewarmMinutes is the idle time before a
	// maintenance request, 0 when paused. Rows stored before these fields
	// existed decode both as 0: no grant.
	PrewarmDailyLimit int `json:"prewarmDailyLimit"`
	PrewarmMinutes    int `json:"prewarmMinutes"`
	// VoiceInstructions is appended to the instructions of the Resident's
	// voice calls; rows stored before it existed decode it as "".
	VoiceInstructions string `json:"voiceInstructions"`
}

type ResidentState struct {
	Mode  string
	Epoch int64
	// OnSinceNS is when the Resident last turned On; 0 for one On since creation.
	OnSinceNS int64
	Settings  ResidentSettings
}

func DefaultResidentSettings() ResidentSettings {
	return ResidentSettings{AutoReply: true, BudgetTokens: 300000, TailTokens: 120000, SegmentTokens: 3000, FoldTokens: 2000, FoldTargetTokens: 2000, MergeFanIn: 6,
		Instructions: ResidentInstructions{Communication: true, Folding: true, Recall: true, Memory: true, Heartbeat: true, SelfManagement: true}}
}

func (r ResidentSettings) Validate() error {
	switch {
	case len(r.Prompt) > maxResidentPromptBytes || !utf8.ValidString(r.Prompt):
		return fmt.Errorf("resident settings: prompt must be valid UTF-8 of at most %d bytes: %w", maxResidentPromptBytes, ErrInvalidState)
	case len(r.VoiceInstructions) > MaxResidentVoiceInstructionsBytes || !utf8.ValidString(r.VoiceInstructions):
		return fmt.Errorf("resident settings: voice instructions must be valid UTF-8 of at most %d bytes: %w", MaxResidentVoiceInstructionsBytes, ErrInvalidState)
	case r.BudgetTokens <= 0 || r.TailTokens <= 0 || r.SegmentTokens <= 0 || r.FoldTokens <= 0:
		return fmt.Errorf("resident settings: token sizes must be positive: %w", ErrInvalidState)
	case r.TailTokens >= r.BudgetTokens || r.SegmentTokens >= r.BudgetTokens:
		return fmt.Errorf("resident settings: tail and segment must be smaller than the budget: %w", ErrInvalidState)
	case r.FoldTokens >= r.SegmentTokens:
		return fmt.Errorf("resident settings: fold must be smaller than the segment: %w", ErrInvalidState)
	case r.FoldTargetTokens < 0 || r.FoldTargetTokens > MaxFoldTargetTokens || r.FoldTargetTokens >= r.SegmentTokens && r.FoldTargetTokens != 0:
		return fmt.Errorf("resident settings: fold target must be 0 or a positive goal smaller than the segment and at most %d: %w", MaxFoldTargetTokens, ErrInvalidState)
	case r.MergeFanIn != 0 && (r.MergeFanIn < 2 || r.MergeFanIn > maxFanIn):
		return fmt.Errorf("resident settings: merge fan-in must be 2 to %d: %w", maxFanIn, ErrInvalidState)
	case r.PrewarmDailyLimit < 0 || r.PrewarmDailyLimit > MaxPrewarmDailyLimit:
		return fmt.Errorf("resident settings: prewarm daily limit must be 0 to %d: %w", MaxPrewarmDailyLimit, ErrInvalidState)
	case r.PrewarmMinutes != 0 && (r.PrewarmMinutes < MinPrewarmMinutes || r.PrewarmMinutes > MaxPrewarmMinutes):
		return fmt.Errorf("resident settings: prewarm minutes must be 0 or %d to %d: %w", MinPrewarmMinutes, MaxPrewarmMinutes, ErrInvalidState)
	case r.PrewarmMinutes != 0 && r.PrewarmDailyLimit == 0:
		return fmt.Errorf("resident settings: prewarm minutes need a positive daily limit from the owner: %w", ErrInvalidState)
	}
	return nil
}

// FanIn is the effective MergeFanIn.
func (r ResidentSettings) FanIn() int {
	if r.MergeFanIn == 0 {
		return 4
	}
	return r.MergeFanIn
}

// ensureResident also upgrades the identity-only table of earlier development
// builds; such a Resident starts Off with default settings.
func ensureResident(tx *sql.Tx) error {
	if _, err := tx.Exec(residentSchema); err != nil {
		return err
	}
	columns, err := tableColumns(tx, "resident")
	if err != nil {
		return err
	}
	for _, column := range []struct{ name, definition string }{
		{"mode", "TEXT NOT NULL DEFAULT 'off' CHECK(mode IN ('on','stopping','off'))"},
		{"epoch", "INTEGER NOT NULL DEFAULT 1 CHECK(epoch>=1)"},
		{"settings", "TEXT NOT NULL DEFAULT ''"},
		{"on_since_ns", "INTEGER NOT NULL DEFAULT 0"},
		{"fold_target_tokens", "INTEGER NOT NULL DEFAULT 0"},
	} {
		if !columns[column.name] {
			if _, err := tx.Exec("ALTER TABLE resident ADD COLUMN " + column.name + " " + column.definition); err != nil {
				return err
			}
		}
	}
	defaults, target, err := encodeResidentSettings(DefaultResidentSettings())
	if err != nil {
		return err
	}
	_, err = tx.Exec("UPDATE resident SET settings=?,fold_target_tokens=? WHERE settings=''", defaults, target)
	return err
}

// encodeResidentSettings splits r into its settings JSON, without
// FoldTargetTokens, and the fold_target_tokens column.
func encodeResidentSettings(r ResidentSettings) (string, int, error) {
	target := r.FoldTargetTokens
	r.FoldTargetTokens = 0
	encoded, err := json.Marshal(r)
	return string(encoded), target, err
}

// CreateResidentWithState creates the Resident conversation, its catalog state,
// and its identity On at epoch 1 in one transaction. When a Resident already
// exists it creates nothing and returns an error wrapping ErrInvalidState.
func (s *Store) CreateResidentWithState(ctx context.Context, id, key string, value json.RawMessage, settings ResidentSettings) error {
	if err := validConversationState(id, key, value); err != nil {
		return err
	}
	return s.createResident(ctx, id, key, value, settings)
}

// CreateResident creates a Resident with default settings and no catalog entry.
func (s *Store) CreateResident(ctx context.Context) (string, error) {
	id, err := newID()
	if err != nil {
		return "", fmt.Errorf("resident ID: %w", err)
	}
	if err = s.createResident(ctx, id, "", nil, DefaultResidentSettings()); err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) createResident(ctx context.Context, id, key string, value json.RawMessage, settings ResidentSettings) error {
	if err := settings.Validate(); err != nil {
		return err
	}
	encoded, target, err := encodeResidentSettings(settings)
	if err != nil {
		return err
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("create resident: %w", err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "INSERT INTO conversations(id) VALUES (?)", id); err != nil {
		return fmt.Errorf("create resident: %w", err)
	}
	result, err := tx.ExecContext(ctx, "INSERT INTO resident(singleton,conversation_id,mode,epoch,settings,fold_target_tokens) VALUES (1,?,?,1,?,?) ON CONFLICT(singleton) DO NOTHING",
		id, ResidentOn, encoded, target)
	if err != nil {
		return fmt.Errorf("create resident: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("create resident: %w", err)
	} else if n == 0 {
		return fmt.Errorf("create resident: resident already exists: %w", ErrInvalidState)
	}
	if key != "" {
		if _, err = tx.ExecContext(ctx, `INSERT INTO state(key,value) VALUES (?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, string(value)); err != nil {
			return fmt.Errorf("create resident: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("create resident: %w", err)
	}
	return nil
}

// Resident returns the lifecycle state of conversation id, or ErrNotFound when
// id is not the Resident.
func (s *Store) Resident(ctx context.Context, id string) (ResidentState, error) {
	var state ResidentState
	var settings string
	var target int
	err := s.db.QueryRowContext(ctx, "SELECT mode,epoch,on_since_ns,settings,fold_target_tokens FROM resident WHERE conversation_id=?", id).Scan(&state.Mode, &state.Epoch, &state.OnSinceNS, &settings, &target)
	if errors.Is(err, sql.ErrNoRows) {
		return ResidentState{}, ErrNotFound
	}
	if err != nil {
		return ResidentState{}, fmt.Errorf("resident: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader([]byte(settings)))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&state.Settings); err != nil {
		return ResidentState{}, fmt.Errorf("resident settings: %w", err)
	}
	if err = decoder.Decode(new(any)); err != io.EOF {
		return ResidentState{}, errors.New("resident settings: trailing data")
	}
	state.Settings.FoldTargetTokens = target
	return state, nil
}

var residentTransitions = map[[2]string]bool{
	{ResidentOn, ResidentStopping}:  true,
	{ResidentStopping, ResidentOff}: true,
	{ResidentOff, ResidentOn}:       true,
}

// TransitionResident moves the Resident from mode from at epoch to mode to,
// only along on -> stopping -> off -> on; off -> on starts epoch+1 and records
// the time as OnSinceNS. A Resident that is no
// longer in (from, epoch) is left unchanged and the error wraps ErrInvalidState.
func (s *Store) TransitionResident(ctx context.Context, id string, epoch int64, from, to string) error {
	if !residentTransitions[[2]string{from, to}] {
		return fmt.Errorf("resident transition %s to %s: %w", from, to, ErrInvalidState)
	}
	next := epoch
	if to == ResidentOn {
		next++
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("resident transition: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, "UPDATE resident SET mode=?,epoch=?,on_since_ns=CASE WHEN ?=? THEN ? ELSE on_since_ns END WHERE conversation_id=? AND mode=? AND epoch=?",
		to, next, to, ResidentOn, time.Now().UnixNano(), id, from, epoch)
	if err != nil {
		return fmt.Errorf("resident transition: %w", err)
	}
	if n, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("resident transition: %w", err)
	} else if n == 0 {
		var exists bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=?)", id).Scan(&exists); err != nil {
			return fmt.Errorf("resident transition: %w", err)
		}
		if !exists {
			return ErrNotFound
		}
		return fmt.Errorf("resident transition %s to %s at epoch %d: stale state: %w", from, to, epoch, ErrInvalidState)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("resident transition: %w", err)
	}
	return nil
}

// ResidentID returns the Resident conversation, or ErrNotFound when the store
// has none. It never creates one.
func (s *Store) ResidentID(ctx context.Context) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, "SELECT conversation_id FROM resident WHERE singleton=1").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("resident: %w", err)
	}
	return id, nil
}

func (s *Store) IsResident(ctx context.Context, id string) (bool, error) {
	var exists bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=?)", id).Scan(&exists); err != nil {
		return false, fmt.Errorf("resident: %w", err)
	}
	return exists, nil
}
