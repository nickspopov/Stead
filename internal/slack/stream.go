package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

func enqueueStreamAborts(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO outbox(id,channel,thread,text,operation,stream_ts,dedup_key)
 SELECT lower(hex(randomblob(16))),draft.channel,draft.thread,'Stopped.','stream_abort',draft.message_ts,'abort/' || draft.id
 FROM outbox draft JOIN inbox i ON i.seq=draft.inbox_seq WHERE draft.operation='stream_start' AND draft.state='accepted' AND i.state IN ('cancelled','interrupted')`)
	return err
}
func (s *Service) stream(ctx context.Context, d delivery) (map[string]json.RawMessage, error) {
	switch d.Operation {
	case "stream_start":
		return nil, &apiError{Code: "draft_placeholders_disabled"}
	case "stream_abort":
		_, err := s.api(ctx, "chat.stopStream", s.cfg.BotToken, map[string]any{"channel": d.Channel, "ts": d.StreamTS, "markdown_text": "\n\n" + d.Text})
		return map[string]json.RawMessage{"ts": json.RawMessage(`"` + d.StreamTS + `"`)}, err
	case "stream_final":
		if strings.HasPrefix(d.Channel, "D") {
			break
		}
		var ts string
		err := s.ledger.db.QueryRowContext(ctx, `SELECT message_ts FROM outbox WHERE inbox_seq=? AND operation='stream_start' AND state='accepted'`, d.InboxSeq).Scan(&ts)
		if err == nil {
			_, err = s.api(ctx, "chat.stopStream", s.cfg.BotToken, map[string]any{"channel": d.Channel, "ts": ts, "markdown_text": d.Text})
			if err == nil {
				return map[string]json.RawMessage{"ts": json.RawMessage(`"` + ts + `"`)}, nil
			}
			var ae *apiError
			if !errors.As(err, &ae) || ae.Unknown || ae.RetryAfter > 0 {
				return nil, err
			}
			// Known non-acceptance (for example an expired stream): send one normal complete answer.
			s.warning("native stream final rejected; using durable message fallback: " + safeAPIError(err))
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	payload := map[string]any{"channel": d.Channel, "markdown_text": d.Text, "client_msg_id": d.ID, "unfurl_links": false, "unfurl_media": false}
	if d.Thread != "" {
		payload["thread_ts"] = d.Thread
	}
	return s.api(ctx, "chat.postMessage", s.cfg.BotToken, payload)
}
