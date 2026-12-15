package slack

import (
	"context"
	"encoding/json"
	"fmt"
)

// RecoverableHandler commits inputID with the engine run, and its final text with terminal state.
// CompletedResponse must look up durable state only; it must never dispatch a model or replay tools.
type RecoverableHandler interface {
	RespondInput(ctx context.Context, conversationID, inputID, text string) (string, error)
	RespondInputWithAttachments(ctx context.Context, conversationID, inputID, text string, attachments []Attachment) (string, error)
	CompletedResponse(ctx context.Context, inputID string) (text string, completed bool, err error)
}

// InputReceipts reports an input's run state; "unknown" means the engine never admitted it.
type InputReceipts interface {
	InputReceipt(ctx context.Context, inputID string) (status, result string, err error)
}

func (s *Service) reconcile(ctx context.Context) error {
	h, ok := s.handler.(RecoverableHandler)
	if !ok {
		return nil
	}
	rows, err := s.ledger.db.QueryContext(ctx, `SELECT seq,body,recover,resident_epoch,route_id FROM inbox WHERE state='interrupted' AND (steer_root=0 OR steer_root=seq) AND kind IN ('message','mention','attachment_update') ORDER BY seq`)
	if err != nil {
		return err
	}
	var pending []queued
	eligible := map[int64]bool{}
	for rows.Next() {
		var q queued
		var marked bool
		if err = rows.Scan(&q.Seq, &q.Body, &marked, &q.ResidentEpoch, &q.RouteID); err != nil {
			rows.Close()
			return err
		}
		if err = json.Unmarshal([]byte(q.Body), &q.Event); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, q)
		eligible[q.Seq] = marked
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, q := range pending {
		if q.ResidentEpoch > 0 {
			if err = s.reconcileResident(ctx, q, eligible[q.Seq]); err != nil {
				return err
			}
			continue
		}
		text, completed, err := h.CompletedResponse(ctx, s.ledger.inputID(q.Seq))
		if err != nil {
			return fmt.Errorf("Slack engine delivery reconciliation: %w", err)
		}
		if !completed {
			if err = s.replayUnstarted(ctx, q, eligible[q.Seq]); err != nil {
				return err
			}
			continue
		}
		q.Recovered = true
		if err = s.ledger.finish(ctx, q, text, true); err != nil {
			return err
		}
	}
	return nil
}

// replayUnstarted requeues an input claimed before a stop that never reached the
// engine (it waited for the conversation gate): no run exists, so nothing was
// executed and running it now is its first and only run. The recover mark is
// cleared only once the receipt is classified.
func (s *Service) replayUnstarted(ctx context.Context, q queued, eligible bool) error {
	receipts, ok := s.handler.(InputReceipts)
	if !ok || !eligible {
		return nil
	}
	status, _, err := receipts.InputReceipt(ctx, s.ledger.inputID(q.Seq))
	if err != nil {
		return err
	}
	if status != "unknown" {
		_, err = s.ledger.db.ExecContext(ctx, `UPDATE inbox SET recover=0 WHERE seq=?`, q.Seq)
		return err
	}
	if q.ResidentEpoch > 0 {
		_, live, err := s.residentRoute(ctx, q)
		if err != nil {
			return err
		}
		if !live {
			_, err = s.ledger.db.ExecContext(ctx, `UPDATE inbox SET state='ignored',recover=0,error=? WHERE seq=? AND state='interrupted'`, residentFencedNote, q.Seq)
			return err
		}
	}
	_, err = s.ledger.db.ExecContext(ctx, `UPDATE inbox SET state='pending',steer_root=0,recover=0,error='' WHERE seq=? AND state='interrupted'`, q.Seq)
	return err
}
