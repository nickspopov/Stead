package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Seen is a position up to which the owner has seen a conversation. Its parts
// are independent: the newest local reply by message ID, the newest explicit
// Resident action by seq, the newest ended run, and the newest failed job
// occurrence (tasks.Service.FailedJobs). A zero part says nothing.
type Seen struct {
	MessageID, ActionSeq int64
	RunID                string
	FailedJob            int64
}

// Unseen names the newest thing of each kind the owner has not seen; a zero
// part means none. FailedRun is the conversation's newest run when it failed or
// was interrupted: a newer run supersedes a failure. SeenFailedJob is the
// watermark to compare with the task queue's failures.
type Unseen struct {
	MessageID, ActionSeq int64
	FailedRun            string
	SeenFailedJob        int64
	// ReadFrom is the message after which reading resumes: what was seen, or
	// the input the first unseen reply answers when that is newer.
	ReadFrom int64
}

// ensureSeen adds the owner's watermarks to conversations. They are columns, so
// an older version can still delete a conversation. All that exists when they
// are added counts as seen, also a run that the coming start will find interrupted.
func ensureSeen(tx *sql.Tx) error {
	columns, err := tableColumns(tx, "conversations")
	if err != nil || columns["seen_message_id"] {
		return err
	}
	_, err = tx.Exec(`ALTER TABLE conversations ADD COLUMN seen_message_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE conversations ADD COLUMN seen_action_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE conversations ADD COLUMN seen_run_id TEXT NOT NULL DEFAULT '';
ALTER TABLE conversations ADD COLUMN seen_failed_job INTEGER NOT NULL DEFAULT 0;
UPDATE conversations SET seen_message_id=` + newestMessage + `,seen_action_seq=` + newestAction + `,
    seen_run_id=COALESCE((SELECT id FROM runs WHERE conversation_id=conversations.id ORDER BY rowid DESC LIMIT 1),'')`)
	return err
}

// A report must name something the conversation shows the owner: in the
// Resident only local answers, elsewhere any row of the transcript.
const (
	knownMessage = `EXISTS(SELECT 1 FROM messages m WHERE m.id=?1 AND m.conversation_id=conversations.id)
        AND (NOT EXISTS(SELECT 1 FROM resident r WHERE r.conversation_id=conversations.id) OR EXISTS(SELECT 1 FROM runs r WHERE r.conversation_id=conversations.id AND r.final_message_id=?1 AND r.final_audience='local'))`
	knownAction = "EXISTS(SELECT 1 FROM resident_actions a WHERE a.seq=?2 AND a.conversation_id=conversations.id AND a.audience='local')"
)

const (
	newestMessage = "COALESCE((SELECT MAX(id) FROM messages WHERE conversation_id=conversations.id),0)"
	newestAction  = "COALESCE((SELECT MAX(seq) FROM resident_actions WHERE conversation_id=conversations.id),0)"
	// newestEnded is the newest run whose outcome is known; one still going has its outcome to come.
	newestEnded = "(SELECT id FROM runs WHERE conversation_id=conversations.id AND status<>'running' ORDER BY rowid DESC LIMIT 1)"
)

const unseenQuery = `WITH local AS (SELECT c.id,c.seen_message_id AS seen,c.seen_run_id,c.seen_failed_job,
    (SELECT MIN(r.final_message_id) FROM runs r WHERE r.conversation_id=c.id AND r.final_audience='local' AND r.final_message_id>c.seen_message_id) AS first,
    (SELECT MAX(r.final_message_id) FROM runs r WHERE r.conversation_id=c.id AND r.final_audience='local' AND r.final_message_id>c.seen_message_id) AS last,
    (SELECT r.id FROM runs r WHERE r.rowid=(SELECT MAX(x.rowid) FROM runs x WHERE x.conversation_id=c.id)) AS run,
    (SELECT MAX(a.seq) FROM resident_actions a WHERE a.conversation_id=c.id AND a.audience='local' AND a.seq>c.seen_action_seq) AS action
FROM conversations c WHERE c.background_since IS NULL AND substr(c.id,1,?1)<>?2 AND (?3='' OR c.id=?3))
SELECT l.id,COALESCE(l.last,0),COALESCE(l.action,0),
    COALESCE((SELECT r.id FROM runs r WHERE r.id=l.run AND r.status IN ('failed','interrupted') AND r.id<>l.seen_run_id),''),
    l.seen_failed_job,
    MAX(l.seen,COALESCE((SELECT MAX(m.id) FROM messages m WHERE m.conversation_id=l.id AND m.role='user' AND m.id<COALESCE(l.first,9223372036854775807)),0))
FROM local l`

// Unseen returns what the owner has not seen, by conversation; an empty id
// means every conversation. Those in Background are absent: nothing in them
// waits to be seen.
func (s *Store) Unseen(ctx context.Context, id string) (map[string]Unseen, error) {
	rows, err := s.db.QueryContext(ctx, unseenQuery, len(archivePrefix), archivePrefix, id)
	if err != nil {
		return nil, fmt.Errorf("read unseen: %w", err)
	}
	defer rows.Close()
	out := map[string]Unseen{}
	for rows.Next() {
		var conversation string
		var u Unseen
		if err := rows.Scan(&conversation, &u.MessageID, &u.ActionSeq, &u.FailedRun, &u.SeenFailedJob, &u.ReadFrom); err != nil {
			return nil, fmt.Errorf("read unseen: %w", err)
		}
		out[conversation] = u
	}
	return out, rows.Err()
}

// MarkSeen raises the owner's watermarks of conversation id to seen and reports
// whether any rose. Each part only moves forward, so late, repeated and
// reordered reports are harmless. A message, action or run that this
// conversation does not have, or a run still going, is ignored. The caller
// checks FailedJob, which lives in the task database.
func (s *Store) MarkSeen(ctx context.Context, id string, seen Seen) (changed bool, err error) {
	s.writer.Lock()
	defer s.writer.Unlock()
	// One connection and the writer lock make read and write one step.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("mark seen: %w", err)
	}
	defer tx.Rollback()
	var was, now Seen
	err = tx.QueryRowContext(ctx, `SELECT seen_message_id,seen_action_seq,seen_run_id,seen_failed_job,
    CASE WHEN `+knownMessage+` THEN MAX(seen_message_id,?1) ELSE seen_message_id END,
    CASE WHEN `+knownAction+` THEN MAX(seen_action_seq,?2) ELSE seen_action_seq END,
    COALESCE((SELECT r.id FROM runs r WHERE r.id=?3 AND r.conversation_id=conversations.id AND r.status<>'running'
        AND r.rowid>COALESCE((SELECT o.rowid FROM runs o WHERE o.id=seen_run_id),0)),seen_run_id),
    MAX(seen_failed_job,?4)
FROM conversations WHERE id=?5`, seen.MessageID, seen.ActionSeq, seen.RunID, seen.FailedJob, id).
		Scan(&was.MessageID, &was.ActionSeq, &was.RunID, &was.FailedJob, &now.MessageID, &now.ActionSeq, &now.RunID, &now.FailedJob)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("conversation %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("mark seen: %w", err)
	}
	if now == was {
		return false, nil
	}
	if _, err = tx.ExecContext(ctx, "UPDATE conversations SET seen_message_id=?,seen_action_seq=?,seen_run_id=?,seen_failed_job=? WHERE id=?", now.MessageID, now.ActionSeq, now.RunID, now.FailedJob, id); err == nil {
		err = tx.Commit()
	}
	if err != nil {
		return false, fmt.Errorf("mark seen: %w", err)
	}
	return true, nil
}

// RunSeen reports whether the owner has seen one thing of conversation id: the
// local reply with message ID or action seq in item when it names one, else the
// outcome of run item.RunID, its answer or its failure. In Background nothing
// waits to be seen, so everything counts as seen.
func (s *Store) RunSeen(ctx context.Context, id string, item Seen) (seen bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT background_since IS NOT NULL OR CASE
    WHEN ?1>0 THEN seen_message_id>=?1
    WHEN ?2>0 THEN seen_action_seq>=?2
    ELSE COALESCE((SELECT CASE WHEN r.status='completed' THEN COALESCE(r.final_message_id<=seen_message_id,0)
            ELSE r.rowid<=COALESCE((SELECT o.rowid FROM runs o WHERE o.id=seen_run_id),0) END
        FROM runs r WHERE r.id=?3 AND r.conversation_id=conversations.id),0) END
FROM conversations WHERE id=?4`, item.MessageID, item.ActionSeq, item.RunID, id).Scan(&seen)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("conversation %q: %w", id, ErrNotFound)
	}
	if err != nil {
		return false, fmt.Errorf("read seen: %w", err)
	}
	return seen, nil
}
