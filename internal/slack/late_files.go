package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// attachLate records source identity and file identity separately from the original prompt.
// A pending source is enriched in-place; an already dispatched source gets one file-only amendment.
func attachLate(ctx context.Context, tx *sql.Tx, physical string, incoming []Attachment) error {
	var seq int64
	var body, state, routeID string
	var epoch int64
	err := tx.QueryRowContext(ctx, `SELECT seq,body,state,route_id,resident_epoch FROM inbox WHERE physical=? AND kind IN ('message','mention')`, physical).Scan(&seq, &body, &state, &routeID, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var original inbound
	if err = json.Unmarshal([]byte(body), &original); err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, f := range original.Files {
		seen[f.ID] = true
	}
	var added []Attachment
	for _, f := range incoming {
		if f.ID != "" && !seen[f.ID] {
			f.Path = ""
			f.Error = ""
			original.Files = append(original.Files, f)
			added = append(added, f)
			seen[f.ID] = true
		}
	}
	if len(added) == 0 {
		return nil
	}
	updated, err := json.Marshal(original)
	if err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE inbox SET body=? WHERE seq=?`, string(updated), seq); err != nil {
		return err
	}
	if state != "running" && state != "done" {
		return nil
	}
	for _, f := range added {
		amendment := original
		amendment.Kind = "attachment_update"
		amendment.SourceSeq = seq
		amendment.EventID = "attachment/" + physical + "/" + f.ID
		amendment.Files = []Attachment{f}
		amendment.Text = fmt.Sprintf("Attachment update for Slack message %s. This is newly available file content only, not a replay of the original request. Do not repeat earlier actions or external side effects automatically.", original.TS)
		amendmentBody, err := json.Marshal(amendment)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO inbox(physical,body,kind,channel,thread,route_id,source_seq,resident_epoch) VALUES(?,?,'attachment_update',?,?,?,?,?)`, amendment.EventID, string(amendmentBody), amendment.Channel, amendment.Thread, routeID, seq, epoch)
		if err != nil {
			return err
		}
	}
	return nil
}
func (s *Service) sharedFile(ctx context.Context, q queued) error {
	e := q.Event
	if len(e.Files) != 1 {
		return s.ledger.ignore(ctx, q)
	}
	fileID := e.Files[0].ID
	info, err := s.api(ctx, "files.info", s.cfg.BotToken, map[string]any{"file": fileID})
	if err != nil {
		s.warning("late attachment metadata unavailable: " + safeAPIError(err))
		return s.ledger.markEvent(ctx, q, "failed", "late attachment metadata unavailable")
	}
	var file struct {
		ID, Name, User string
		MIME           string `json:"mimetype"`
		Shares         map[string]map[string][]struct {
			TS string `json:"ts"`
		} `json:"shares"`
	}
	if err = json.Unmarshal(info["file"], &file); err != nil || file.ID != fileID || file.User != s.cfg.OwnerUserID {
		return s.ledger.markEvent(ctx, q, "ignored", "file ownership mismatch")
	}
	s.ledger.mu.Lock()
	defer s.ledger.mu.Unlock()
	tx, err := s.ledger.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	matched := false
	count := 0
	for _, channels := range file.Shares {
		for channel, shares := range channels {
			if e.Channel != "" && channel != e.Channel {
				continue
			}
			for _, share := range shares {
				count++
				if count > 100 {
					break
				}
				physical := e.Workspace + "/" + channel + "/" + share.TS
				var n int
				if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM inbox WHERE physical=? AND kind IN ('message','mention')`, physical).Scan(&n); err != nil {
					return err
				}
				if n == 0 {
					continue
				}
				if err = attachLate(ctx, tx, physical, []Attachment{{ID: file.ID, Name: file.Name, MIME: file.MIME}}); err != nil {
					return err
				}
				matched = true
			}
		}
	}
	state, why := "done", ""
	if !matched {
		state = "ignored"
		why = "no recorded owner message matched file share"
	}
	_, err = tx.ExecContext(ctx, `UPDATE inbox SET state=?,error=? WHERE seq=? AND state='pending'`, state, why, q.Seq)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (l *ledger) markEvent(ctx context.Context, q queued, state, why string) error {
	_, err := l.db.ExecContext(ctx, `UPDATE inbox SET state=?,error=? WHERE seq=? AND state='pending'`, state, why, q.Seq)
	return err
}
