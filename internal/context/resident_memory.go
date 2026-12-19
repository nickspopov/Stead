package context

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/nickspopov/stead/internal/memory"
)

// MemoryCursor pins the committed memory and session notes in the
// Resident's system text and records what memory-update rows have told it
// since. It is written only together with such a row, or when the pin moves.
type MemoryCursor struct {
	// Epoch and Prefix identify the run settings the pin was made under:
	// the Resident's epoch and a digest of its base prompt and model.
	Epoch  int64  `json:"epoch"`
	Prefix string `json:"prefix"`
	// Base is the memory revision and Notes the session notes in the
	// system text.
	Base  string `json:"base"`
	Notes string `json:"notes"`
	// Seen is the newest revision and NotesSeen the digest of the notes a
	// row has told the Resident about.
	Seen      string `json:"seen"`
	NotesSeen string `json:"notesSeen"`
	// Live are the memory-update rows that hold the changes since Base.
	Live []int64 `json:"live,omitempty"`
}

// MemoryCursorKey is the state key of a conversation's memory cursor.
func MemoryCursorKey(id string) string { return "context:memory-cursor:" + id }

// NotesDigest identifies session notes in a memory cursor.
func NotesDigest(notes string) string {
	sum := sha256.Sum256([]byte(notes))
	return hex.EncodeToString(sum[:])
}

// MemoryCursor returns the conversation's memory cursor; found is false
// when nothing was pinned yet.
func (m *Manager) MemoryCursor(ctx context.Context, id string) (cursor MemoryCursor, found bool, err error) {
	raw, err := m.state.GetState(ctx, MemoryCursorKey(id))
	if err != nil || len(raw) == 0 {
		return cursor, false, err
	}
	return cursor, true, json.Unmarshal(raw, &cursor)
}

// pinnedMemory is the snapshot and notes the Resident's system text shows:
// those of its cursor, or the current ones before anything was pinned.
func (m *Manager) pinnedMemory(ctx context.Context, id string) (memory.Snapshot, string, error) {
	cursor, found, err := m.MemoryCursor(ctx, id)
	if err != nil {
		return memory.Snapshot{}, "", err
	}
	if found {
		snapshot, err := m.memory.SnapshotAt(ctx, cursor.Base)
		return snapshot, cursor.Notes, err
	}
	snapshot, err := m.memory.Snapshot(ctx)
	if err != nil {
		return memory.Snapshot{}, "", err
	}
	var notes string
	err = m.get(ctx, "context:notes:"+id, &notes)
	return snapshot, notes, err
}
