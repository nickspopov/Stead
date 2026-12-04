package tasks

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// FinalDelivery is where the final text of a run goes, read from its work row
// by the rules finishState and notifyParents apply.
type FinalDelivery struct {
	// Owner: owner-admitted input; the host delivers its final text to a
	// nonempty Destination, which reaches Slack only when that target is
	// Slack-routed. Other work's final text is not delivered.
	Owner       bool
	Destination string
	// Parent: a child's final text reaches its parent as a notice;
	// ParentEvenEmpty: also when it is empty (the brief, a parent's message,
	// or any turn of a waiting child).
	Parent, ParentEvenEmpty bool
}

// ownerInput is owner input admitted through the queue (local API, session
// creation); its final text keeps its delivery.
func ownerInput(sender, jobID, key string) bool {
	return sender == "" && jobID == "" && (strings.HasPrefix(key, "local:") || strings.HasPrefix(key, "session-create:"))
}

// noticeIsUpdate: a child's notice for work its parent did not assign is an
// update, and an empty completed update wakes nobody. notifyParent 3 is a
// waiting child's answer to its parent: an update, as its completion waits.
func noticeIsUpdate(sender, parent string, notifyParent int) bool {
	return notifyParent == 3 || (sender != parent && notifyParent != 2)
}

func finalDelivery(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, workID string) (FinalDelivery, bool, error) {
	var d FinalDelivery
	var sender, jobID, key, parent string
	var notify int
	var waiting bool
	err := q.QueryRowContext(ctx, `SELECT w.destination,w.sender_id,w.job_id,COALESCE(w.dedup_key,''),w.notify_parent,COALESCE(a.parent_id,''),COALESCE(a.deferred_work,'')<>'' FROM work w LEFT JOIN agents a ON a.id=w.conversation_id WHERE w.id=?`, workID).Scan(&d.Destination, &sender, &jobID, &key, &notify, &parent, &waiting)
	if errors.Is(err, sql.ErrNoRows) {
		return FinalDelivery{}, false, nil
	}
	if err != nil {
		return FinalDelivery{}, false, err
	}
	d.Owner = ownerInput(sender, jobID, key)
	d.Parent = notify != 0 || waiting
	d.ParentEvenEmpty = waiting || (d.Parent && !noticeIsUpdate(sender, parent, notify))
	return d, true, nil
}

// FinalDelivery reports where the final text of the run admitted as a
// "task:" input key goes; ok is false when no such work exists.
func (s *Service) FinalDelivery(ctx context.Context, inputKey string) (FinalDelivery, bool, error) {
	return finalDelivery(ctx, s.db, strings.TrimPrefix(inputKey, "task:"))
}
