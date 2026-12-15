package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
)

// residentInspectionSchema lets the inspection page a conversation's runs
// by keyset without scanning other conversations' runs.
const residentInspectionSchema = `CREATE INDEX IF NOT EXISTS runs_conversation ON runs(conversation_id);`

// The inspection page queries; arguments are conversation, keyset bound and
// limit. Run order is the runs rowid, as RecentRuns.
const (
	inspectionRunsQuery = `SELECT r.rowid,r.id,r.status,r.reply,COALESCE(r.started_ns,0),COALESCE(r.finished_ns,0),COALESCE(r.final_message_id,0),
    COALESCE(r.final_target_id,0),r.final_audience,COALESCE(m.text,'')
FROM runs r LEFT JOIN messages m ON m.id=r.final_message_id
WHERE r.conversation_id=? AND r.rowid<? ORDER BY r.rowid DESC LIMIT ?`
	inspectionFoldsQuery = `SELECT s.id,s.level,s.from_id,s.through_id,length(CAST(s.text AS BLOB)),s.model,s.created_ns,
    COALESCE((SELECT m.created_ns FROM messages m WHERE m.id=s.from_id),0),COALESCE((SELECT m.created_ns FROM messages m WHERE m.id=s.through_id),0)
FROM summaries s WHERE s.conversation_id=? AND s.level>=1 AND s.id<? ORDER BY s.id DESC LIMIT ?`
)

// InspectionInput is one input row of a run, by source class only. Audience
// and Outcome are set for direct inputs, as ResidentRun reports them.
type InspectionInput struct {
	MessageID int64
	CreatedNS int64
	Kind      string
	Via       string
	Event     string
	JobKind   string
	Audience  string
	Outcome   string
}

// InspectionRun is one run with its facts and none of its text. Times are
// zero when unknown; FinishedNS is zero while running. ModelEvents are the
// run's model events, whose detail carries usage.
type InspectionRun struct {
	Cursor         int64
	RunID          string
	Status         string
	Reply          string
	StartedNS      int64
	FinishedNS     int64
	Inputs         []InspectionInput
	FinalMessageID int64
	FinalEmpty     bool
	FinalTargetID  int64
	FinalAudience  string
	// Actions are this run's explicit actions with Text cleared.
	Actions     []ResidentAction
	ModelCalls  int
	ToolCalls   int
	FailedCalls int
	ModelNS     int64
	ToolNS      int64
	Failure     string
	ModelEvents []RunEvent
}

// InspectionFold is a fold record without its text.
type InspectionFold struct {
	ID        int64
	Level     int
	FromID    int64
	ThroughID int64
	FromNS    int64
	ThroughNS int64
	TextBytes int
	Model     string
	CreatedNS int64
}

// InspectionActivity is the newest run, direct input and action of the
// Resident, each nil when there is none.
type InspectionActivity struct {
	LastRun    *InspectionRun
	LastInput  *InspectionInput
	LastAction *ResidentAction
}

func keysetBound(before int64) int64 {
	if before <= 0 {
		return math.MaxInt64
	}
	return before
}

// ResidentInspectionRuns pages the conversation's runs strictly before cursor
// (0 for the newest), newest first. next is the cursor of the oldest returned
// run when older runs exist, else 0.
func (s *Store) ResidentInspectionRuns(ctx context.Context, id string, before int64, limit int) (runs []InspectionRun, next int64, err error) {
	rows, err := s.db.QueryContext(ctx, inspectionRunsQuery, id, keysetBound(before), limit+1)
	if err != nil {
		return nil, 0, fmt.Errorf("inspection runs: %w", err)
	}
	for rows.Next() {
		var r InspectionRun
		var final string
		if err = rows.Scan(&r.Cursor, &r.RunID, &r.Status, &r.Reply, &r.StartedNS, &r.FinishedNS, &r.FinalMessageID, &r.FinalTargetID, &r.FinalAudience, &final); err != nil {
			rows.Close()
			return nil, 0, fmt.Errorf("inspection runs: %w", err)
		}
		if r.Status == "running" {
			r.FinishedNS = 0
		}
		r.FinalEmpty = r.FinalMessageID != 0 && strings.TrimSpace(final) == ""
		runs = append(runs, r)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, 0, fmt.Errorf("inspection runs: %w", err)
	}
	if len(runs) > limit {
		runs = runs[:limit]
		next = runs[limit-1].Cursor
	}
	for i := range runs {
		if err = s.inspectRun(ctx, &runs[i]); err != nil {
			return nil, 0, fmt.Errorf("inspection run %s: %w", runs[i].RunID, err)
		}
	}
	return runs, next, nil
}

// inspectRun adds a run's inputs, actions and event facts.
func (s *Store) inspectRun(ctx context.Context, r *InspectionRun) error {
	outcomes := map[int64]ResidentInput{}
	if r.Reply != "" {
		view, err := s.ResidentRun(ctx, r.RunID)
		if err != nil {
			return err
		}
		for _, in := range view.Inputs {
			outcomes[in.MessageID] = in
		}
		for _, a := range view.Actions {
			a.Text, a.ID, a.InputKey = "", "", ""
			r.Actions = append(r.Actions, a)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.source,COALESCE(m.created_ns,0) FROM messages m
WHERE m.id IN (SELECT input_message_id FROM runs WHERE id=?1 UNION SELECT message_id FROM run_inputs WHERE run_id=?1) ORDER BY m.id`, r.RunID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var in InspectionInput
		var raw string
		if err = rows.Scan(&in.MessageID, &raw, &in.CreatedNS); err != nil {
			rows.Close()
			return err
		}
		var source Source
		if raw != "" && json.Unmarshal([]byte(raw), &source) == nil {
			in.Kind, in.Via, in.Event, in.JobKind = source.Kind, source.Via, source.Event, source.JobKind
		}
		direct := outcomes[in.MessageID]
		in.Audience, in.Outcome = direct.Audience, direct.Outcome
		r.Inputs = append(r.Inputs, in)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	events, err := s.RunEvents(ctx, r.RunID)
	if err != nil {
		return err
	}
	for _, e := range events {
		if (e.Kind == "model" || e.Kind == "tool") && e.Status != "ok" {
			r.FailedCalls++
		}
		switch {
		case e.Kind == "model":
			r.ModelCalls++
			r.ModelNS += e.FinishedNS - e.StartedNS
			r.ModelEvents = append(r.ModelEvents, e)
		case e.Kind == "tool":
			r.ToolCalls++
			r.ToolNS += e.FinishedNS - e.StartedNS
		case strings.HasPrefix(e.Detail, FailurePrefix) && KnownFailure(strings.TrimPrefix(e.Detail, FailurePrefix)):
			r.Failure = strings.TrimPrefix(e.Detail, FailurePrefix)
		}
	}
	return nil
}

// ResidentInspectionFolds pages the conversation's fold records (level 1 or
// more) strictly before record ID before (0 for the newest), newest first.
func (s *Store) ResidentInspectionFolds(ctx context.Context, id string, before int64, limit int) (folds []InspectionFold, next int64, err error) {
	rows, err := s.db.QueryContext(ctx, inspectionFoldsQuery, id, keysetBound(before), limit+1)
	if err != nil {
		return nil, 0, fmt.Errorf("inspection folds: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var f InspectionFold
		if err = rows.Scan(&f.ID, &f.Level, &f.FromID, &f.ThroughID, &f.TextBytes, &f.Model, &f.CreatedNS, &f.FromNS, &f.ThroughNS); err != nil {
			return nil, 0, fmt.Errorf("inspection folds: %w", err)
		}
		folds = append(folds, f)
	}
	if err = rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("inspection folds: %w", err)
	}
	if len(folds) > limit {
		folds = folds[:limit]
		next = folds[limit-1].ID
	}
	return folds, next, nil
}

// FoldLevels counts the given fold records of conversation id by level.
func (s *Store) FoldLevels(ctx context.Context, id string, folds []int64) (map[int]int, error) {
	ids, err := json.Marshal(folds)
	if err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT level,COUNT(*) FROM summaries WHERE id IN (SELECT value FROM json_each(?)) AND conversation_id=? GROUP BY level`, string(ids), id)
	if err != nil {
		return nil, fmt.Errorf("fold levels: %w", err)
	}
	defer rows.Close()
	levels := map[int]int{}
	for rows.Next() {
		var level, n int
		if err = rows.Scan(&level, &n); err != nil {
			return nil, fmt.Errorf("fold levels: %w", err)
		}
		levels[level] = n
	}
	return levels, rows.Err()
}

// ResidentActivity reads the newest run, direct input and action of
// Resident conversation id.
func (s *Store) ResidentActivity(ctx context.Context, id string) (InspectionActivity, error) {
	var a InspectionActivity
	var run InspectionRun
	var final string
	err := s.db.QueryRowContext(ctx, inspectionRunsQuery, id, int64(math.MaxInt64), 1).
		Scan(&run.Cursor, &run.RunID, &run.Status, &run.Reply, &run.StartedNS, &run.FinishedNS, &run.FinalMessageID, &run.FinalTargetID, &run.FinalAudience, &final)
	if err == nil {
		if run.Status == "running" {
			run.FinishedNS = 0
		}
		a.LastRun = &run
	} else if !errors.Is(err, sql.ErrNoRows) {
		return a, fmt.Errorf("resident activity: %w", err)
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.id,m.source,COALESCE(i.input_key,''),COALESCE(m.created_ns,0) FROM messages m LEFT JOIN run_inputs i ON i.message_id=m.id
WHERE m.conversation_id=? AND `+residentChatCandidate+` ORDER BY m.created_ns DESC,m.id DESC`, id)
	if err != nil {
		return a, fmt.Errorf("resident activity: %w", err)
	}
	for a.LastInput == nil && rows.Next() {
		var in InspectionInput
		var raw, key string
		if err = rows.Scan(&in.MessageID, &raw, &key, &in.CreatedNS); err != nil {
			rows.Close()
			return a, fmt.Errorf("resident activity: %w", err)
		}
		if audience, ok := directAudience(raw, key); ok {
			in.Audience = audience
			a.LastInput = &in
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return a, fmt.Errorf("resident activity: %w", err)
	}
	actions, err := scanActions(s.db.QueryContext(ctx, residentActionColumns+" WHERE conversation_id=? ORDER BY seq DESC LIMIT 1", id))
	if err != nil {
		return a, fmt.Errorf("resident activity: %w", err)
	}
	if len(actions) == 1 {
		action := actions[0]
		action.Text, action.ID, action.InputKey = "", "", ""
		a.LastAction = &action
	}
	return a, nil
}
