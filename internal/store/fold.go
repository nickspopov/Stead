package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// maxFanIn bounds the children of one merged record and so the probes that
// validate it.
const maxFanIn = 16

// The level>=1 terms let SQLite use the partial index summaries_tier.
const (
	foldAtQuery = `SELECT ` + summaryColumns + ` FROM summaries WHERE conversation_id=? AND level=? AND level>=1 AND from_id=?`
	// foldOverlapQuery finds a record of the level whose range meets
	// [?3, ?4] from another start: the previous start or one inside.
	foldOverlapQuery = `SELECT id FROM (
    SELECT id FROM (SELECT id,through_id FROM summaries WHERE conversation_id=?1 AND level=?2 AND level>=1 AND from_id<?3 ORDER BY from_id DESC LIMIT 1) WHERE through_id>=?3
    UNION ALL
    SELECT id FROM (SELECT id FROM summaries WHERE conversation_id=?1 AND level=?2 AND level>=1 AND from_id>?3 AND from_id<=?4 ORDER BY from_id LIMIT 1)
) LIMIT 1`
	foldMessageQuery = `SELECT EXISTS(SELECT 1 FROM messages WHERE conversation_id=? AND id=?)`
	nextMessageQuery = `SELECT id FROM messages WHERE conversation_id=? AND id>? ORDER BY id LIMIT 1`
)

// FoldAt returns the conversation's record of level (1 or more) that starts
// at message from; a missing one is ErrNotFound.
func (s *Store) FoldAt(ctx context.Context, conversation string, level int, from int64) (SummaryRecord, error) {
	if level < 1 {
		return SummaryRecord{}, fmt.Errorf("fold level %d: %w", level, ErrInvalidState)
	}
	r, err := scanSummary(s.db.QueryRowContext(ctx, foldAtQuery, conversation, level, from))
	if errors.Is(err, sql.ErrNoRows) {
		return SummaryRecord{}, fmt.Errorf("fold %s L%d from %d: %w", conversation, level, from, ErrNotFound)
	}
	if err != nil {
		return SummaryRecord{}, fmt.Errorf("read fold: %w", err)
	}
	return r, nil
}

// AddFold prepares a Resident record of level 1 or more, referenced by
// nothing, while the Resident is On at epoch. The first record at a
// (level, start) wins: a later one returns it unchanged. Level 1 covers
// messages of the conversation; level n > 1 covers 2 to maxFanIn
// consecutive level n-1 records exactly. A record that overlaps another
// start of its level is refused.
func (s *Store) AddFold(ctx context.Context, r SummaryRecord, epoch int64) (SummaryRecord, error) {
	if r.ID != 0 || r.ConversationID == "" || r.FromID <= 0 || r.ThroughID < r.FromID || r.Text == "" || r.CreatedNS <= 0 || r.Level < 1 || r.PreviousID != 0 {
		return SummaryRecord{}, errors.New("store: invalid fold record")
	}
	s.writer.Lock()
	defer s.writer.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	defer tx.Rollback()
	var on bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM resident WHERE conversation_id=? AND mode=? AND epoch=?)", r.ConversationID, ResidentOn, epoch).Scan(&on); err != nil {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	if !on {
		return SummaryRecord{}, fmt.Errorf("add fold: %s is not the Resident On at epoch %d: %w", r.ConversationID, epoch, ErrInvalidState)
	}
	existing, err := scanSummary(tx.QueryRowContext(ctx, foldAtQuery, r.ConversationID, r.Level, r.FromID))
	if err == nil {
		return existing, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	if r.Level == 1 {
		err = foldMessages(ctx, tx, r)
	} else {
		err = foldChildren(ctx, tx, r)
	}
	if err != nil {
		return SummaryRecord{}, err
	}
	var overlap int64
	err = tx.QueryRowContext(ctx, foldOverlapQuery, r.ConversationID, r.Level, r.FromID, r.ThroughID).Scan(&overlap)
	if err == nil {
		return SummaryRecord{}, fmt.Errorf("add fold: L%d [m%d] to [m%d] overlaps record %d: %w", r.Level, r.FromID, r.ThroughID, overlap, ErrInvalidState)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO summaries(conversation_id,from_id,through_id,text,model,created_ns,level) VALUES(?,?,?,?,?,?,?)`, r.ConversationID, r.FromID, r.ThroughID, r.Text, r.Model, r.CreatedNS, r.Level)
	if err != nil {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	if r.ID, err = result.LastInsertId(); err != nil {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return SummaryRecord{}, fmt.Errorf("add fold: %w", err)
	}
	return r, nil
}

func foldMessages(ctx context.Context, tx *sql.Tx, r SummaryRecord) error {
	for _, id := range []int64{r.FromID, r.ThroughID} {
		var found bool
		if err := tx.QueryRowContext(ctx, foldMessageQuery, r.ConversationID, id).Scan(&found); err != nil {
			return fmt.Errorf("add fold: %w", err)
		}
		if !found {
			return fmt.Errorf("add fold: [m%d] is not a message of %s: %w", id, r.ConversationID, ErrInvalidState)
		}
	}
	return nil
}

// foldChildren checks that r's range is exactly 2 to maxFanIn level-1
// records, each starting at the conversation's first message after the
// previous one's end.
func foldChildren(ctx context.Context, tx *sql.Tx, r SummaryRecord) error {
	invalid := func(format string, args ...any) error {
		return fmt.Errorf("add fold: L%d [m%d] to [m%d]: %s: %w", r.Level, r.FromID, r.ThroughID, fmt.Sprintf(format, args...), ErrInvalidState)
	}
	from := r.FromID
	for children := 1; ; children++ {
		if children > maxFanIn {
			return invalid("more than %d children", maxFanIn)
		}
		child, err := scanSummary(tx.QueryRowContext(ctx, foldAtQuery, r.ConversationID, r.Level-1, from))
		if errors.Is(err, sql.ErrNoRows) {
			return invalid("no L%d record starts at [m%d]", r.Level-1, from)
		}
		if err != nil {
			return fmt.Errorf("add fold: %w", err)
		}
		through := child.ThroughID
		switch {
		case through == r.ThroughID && children < 2:
			return invalid("one child")
		case through == r.ThroughID:
			return nil
		case through > r.ThroughID:
			return invalid("child from [m%d] ends after it", from)
		}
		err = tx.QueryRowContext(ctx, nextMessageQuery, r.ConversationID, through).Scan(&from)
		if errors.Is(err, sql.ErrNoRows) {
			return invalid("no message after [m%d]", through)
		}
		if err != nil {
			return fmt.Errorf("add fold: %w", err)
		}
	}
}
