package tasks

import (
	"context"
	"database/sql"
	"errors"
)

// ErrJobConflict refuses a job ID already used for another schedule.
var ErrJobConflict = errors.New("tasks: job ID already used for another schedule")

// ScheduleWithID creates spec as job jobID, which makes a retry idempotent. A
// job jobID with the same name, prompt, conversation, interval and kind is
// answered unchanged (created false) without calling admit; any other is
// ErrJobConflict. Otherwise admit decides before the insert.
func (s *Service) ScheduleWithID(ctx context.Context, jobID string, spec JobSpec, admit func() error) (created bool, err error) {
	if spec, err = normalizeSpec(spec); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var name, prompt, conversation, kind string
	var interval int64
	err = tx.QueryRowContext(ctx, `SELECT name,prompt,conversation_id,interval_ns,kind FROM jobs WHERE id=?`, jobID).Scan(&name, &prompt, &conversation, &interval, &kind)
	if err == nil {
		if name != spec.Name || prompt != spec.Prompt || conversation != spec.ConversationID || interval != int64(spec.Interval) || kind != spec.Kind {
			return false, ErrJobConflict
		}
		return false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if err = admit(); err != nil {
		return false, err
	}
	if err = insertJob(ctx, tx, jobFromSpec(jobID, spec), spec.Prompt, ""); err != nil {
		return false, err
	}
	return true, tx.Commit()
}
