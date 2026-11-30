package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxArtifactBytes bounds one published artifact.
const MaxArtifactBytes = 256 << 20

// ArtifactRetentionBytes is the per-profile cap on stored artifact bytes;
// publishing beyond it evicts the oldest artifacts. Tests may lower it.
var ArtifactRetentionBytes int64 = 2 << 30

// artifactProfile names the artifact directory: one store serves one profile.
const artifactProfile = "default"

// ErrArtifactGone reports an artifact that was evicted or whose file is missing.
var ErrArtifactGone = errors.New("artifact evicted or missing")

// Artifact is an agent-published file kept for owner playback only. It is
// never a message row and never provider input. Rows deliberately have no
// foreign key to conversations: purging a conversation leaves its artifacts
// to the retention cap.
type Artifact struct {
	ID             int64
	ConversationID string
	ToolCallID     string
	RunID          string
	SHA256         string
	MIME           string
	Bytes          int64
	Name           string
	Caption        string
	CreatedNS      int64
	Evicted        bool
}

const artifactsSchema = `CREATE TABLE IF NOT EXISTS artifacts (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation_id TEXT NOT NULL,
    tool_call_id TEXT NOT NULL,
    run_id TEXT NOT NULL,
    sha256 TEXT NOT NULL,
    mime TEXT NOT NULL,
    bytes INTEGER NOT NULL,
    name TEXT NOT NULL,
    caption TEXT NOT NULL,
    created_ns INTEGER NOT NULL,
    evicted INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS artifacts_call ON artifacts(conversation_id, tool_call_id);`

func ensureArtifactsTable(tx *sql.Tx) error {
	_, err := tx.Exec(artifactsSchema)
	return err
}

const artifactColumns = `id,conversation_id,tool_call_id,run_id,sha256,mime,bytes,name,caption,created_ns,evicted`

func scanArtifact(row interface{ Scan(...any) error }) (Artifact, error) {
	var a Artifact
	err := row.Scan(&a.ID, &a.ConversationID, &a.ToolCallID, &a.RunID, &a.SHA256, &a.MIME, &a.Bytes, &a.Name, &a.Caption, &a.CreatedNS, &a.Evicted)
	return a, err
}

func (s *Store) artifactDir(ctx context.Context) (string, error) {
	var file string
	if err := s.db.QueryRowContext(ctx, `SELECT file FROM pragma_database_list WHERE name='main'`).Scan(&file); err != nil {
		return "", err
	}
	if file == "" {
		return "", errors.New("artifacts need a file-backed store")
	}
	return filepath.Join(filepath.Dir(file), "artifacts", artifactProfile), nil
}

// sniffArtifactMIME accepts images and the three playable video containers.
func sniffArtifactMIME(head []byte) (string, error) {
	if len(head) >= 12 && string(head[4:8]) == "ftyp" {
		size := int(head[0])<<24 | int(head[1])<<16 | int(head[2])<<8 | int(head[3])
		if string(head[8:12]) == "qt  " {
			return "video/quicktime", nil
		}
		for i := 8; i+4 <= min(size, len(head)); i += 4 {
			if i == 12 {
				continue // minor version
			}
			brand := string(head[i : i+4])
			if strings.HasPrefix(brand, "mp4") || strings.HasPrefix(brand, "iso") || brand == "avc1" || brand == "M4V " {
				return "video/mp4", nil
			}
		}
		return "", errors.New("unsupported ISO media brand; publish MP4, WebM, QuickTime or an image")
	}
	mime := http.DetectContentType(head)
	if mime == "video/webm" || strings.HasPrefix(mime, "image/") {
		return mime, nil
	}
	return "", fmt.Errorf("unsupported artifact type %s; publish MP4, WebM, QuickTime or an image", mime)
}

// PublishArtifact copies src into immutable content-addressed storage, records
// the row and evicts the oldest artifacts beyond ArtifactRetentionBytes. The
// new artifact itself is never evicted.
func (s *Store) PublishArtifact(ctx context.Context, a Artifact, src io.Reader) (Artifact, error) {
	dir, err := s.artifactDir(ctx)
	if err != nil {
		return Artifact{}, err
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return Artifact{}, err
	}
	temp, err := os.CreateTemp(dir, ".publish-*")
	if err != nil {
		return Artifact{}, err
	}
	defer os.Remove(temp.Name())
	head := make([]byte, 512)
	n, err := io.ReadFull(src, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		temp.Close()
		return Artifact{}, err
	}
	head = head[:n]
	if a.MIME, err = sniffArtifactMIME(head); err != nil {
		temp.Close()
		return Artifact{}, err
	}
	sum := sha256.New()
	copied, err := io.Copy(io.MultiWriter(temp, sum), io.MultiReader(bytes.NewReader(head), io.LimitReader(src, MaxArtifactBytes+1-int64(n))))
	if err == nil && copied > MaxArtifactBytes {
		err = fmt.Errorf("artifact exceeds %d MiB", MaxArtifactBytes>>20)
	}
	if err == nil {
		err = temp.Sync()
	}
	if err = errors.Join(err, temp.Close()); err != nil {
		return Artifact{}, err
	}
	a.Bytes, a.SHA256 = copied, hex.EncodeToString(sum.Sum(nil))
	a.CreatedNS, a.Evicted = time.Now().UnixNano(), false

	s.writer.Lock()
	defer s.writer.Unlock()
	final := filepath.Join(dir, a.SHA256)
	if _, statErr := os.Stat(final); errors.Is(statErr, os.ErrNotExist) {
		if err = os.Chmod(temp.Name(), 0400); err == nil {
			err = os.Rename(temp.Name(), final)
		}
		if err != nil {
			return Artifact{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Artifact{}, err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `INSERT INTO artifacts(conversation_id,tool_call_id,run_id,sha256,mime,bytes,name,caption,created_ns) VALUES(?,?,?,?,?,?,?,?,?)`,
		a.ConversationID, a.ToolCallID, a.RunID, a.SHA256, a.MIME, a.Bytes, a.Name, a.Caption, a.CreatedNS)
	if err != nil {
		return Artifact{}, fmt.Errorf("record artifact: %w", err)
	}
	if a.ID, err = result.LastInsertId(); err != nil {
		return Artifact{}, err
	}
	removed, err := evictArtifacts(ctx, tx, a.ID)
	if err != nil {
		return Artifact{}, err
	}
	if err = tx.Commit(); err != nil {
		return Artifact{}, err
	}
	for _, sha := range removed {
		os.Remove(filepath.Join(dir, sha))
	}
	return a, nil
}

// evictArtifacts marks the oldest live artifacts evicted until the distinct
// live content fits the cap, and returns the hashes no live row references.
func evictArtifacts(ctx context.Context, tx *sql.Tx, keep int64) ([]string, error) {
	var removed []string
	for {
		var total int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(bytes),0) FROM (SELECT DISTINCT sha256,bytes FROM artifacts WHERE evicted=0)`).Scan(&total); err != nil {
			return nil, err
		}
		if total <= ArtifactRetentionBytes {
			return removed, nil
		}
		var id int64
		var sha string
		err := tx.QueryRowContext(ctx, `SELECT id,sha256 FROM artifacts WHERE evicted=0 AND id<>? ORDER BY id LIMIT 1`, keep).Scan(&id, &sha)
		if errors.Is(err, sql.ErrNoRows) {
			return removed, nil
		}
		if err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE artifacts SET evicted=1 WHERE id=?`, id); err != nil {
			return nil, err
		}
		var live int
		if err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifacts WHERE evicted=0 AND sha256=?`, sha).Scan(&live); err != nil {
			return nil, err
		}
		if live == 0 {
			removed = append(removed, sha)
		}
	}
}

// ArtifactsForCalls returns the conversation's artifacts (evicted included)
// grouped by tool call id, oldest first.
func (s *Store) ArtifactsForCalls(ctx context.Context, conversationID string, callIDs []string) (map[string][]Artifact, error) {
	out := map[string][]Artifact{}
	if len(callIDs) == 0 {
		return out, nil
	}
	args := []any{conversationID}
	for _, id := range callIDs {
		args = append(args, id)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE conversation_id=? AND tool_call_id IN (?`+strings.Repeat(",?", len(callIDs)-1)+`) ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("read artifacts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		a, err := scanArtifact(rows)
		if err != nil {
			return nil, fmt.Errorf("read artifacts: %w", err)
		}
		out[a.ToolCallID] = append(out[a.ToolCallID], a)
	}
	return out, rows.Err()
}

// OpenArtifact returns the row and its open file. Unknown ids answer
// ErrNotFound; evicted rows and missing files answer ErrArtifactGone.
func (s *Store) OpenArtifact(ctx context.Context, id int64) (Artifact, *os.File, error) {
	a, err := scanArtifact(s.db.QueryRowContext(ctx, `SELECT `+artifactColumns+` FROM artifacts WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Artifact{}, nil, ErrNotFound
	}
	if err != nil {
		return Artifact{}, nil, err
	}
	if a.Evicted {
		return a, nil, ErrArtifactGone
	}
	dir, err := s.artifactDir(ctx)
	if err != nil {
		return Artifact{}, nil, err
	}
	file, err := os.Open(filepath.Join(dir, a.SHA256))
	if errors.Is(err, os.ErrNotExist) {
		return a, nil, ErrArtifactGone
	}
	return a, file, err
}
