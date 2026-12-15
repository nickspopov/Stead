package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"unicode"
)

const residentAnchorText = "Resident request thread."

// residentBody returns the text after "resident message", keeping its whitespace
// except the separator; ok is false for any other command.
func residentBody(text string) (string, bool) {
	rest := text
	for _, word := range []string{"resident", "message"} {
		rest = strings.TrimLeftFunc(rest, unicode.IsSpace)
		after, found := strings.CutPrefix(rest, word)
		if !found || (after != "" && !unicode.IsSpace([]rune(after)[0])) {
			return "", false
		}
		rest = after
	}
	return strings.TrimLeftFunc(rest, unicode.IsSpace), true
}

// residentCommand answers "/stead resident message TEXT". Every refusal is an
// ephemeral control reply with no route or inbox row. Acceptance only queues the
// fixed visible anchor; the request reaches the Resident when delivered accepts it.
func (s *Service) residentCommand(ctx context.Context, qp *queued) (string, error) {
	e := qp.Event
	body, ok := residentBody(e.Text)
	if !ok || strings.TrimSpace(body) == "" {
		return "Usage: /stead resident message TEXT, in your DM with the app.", nil
	}
	if e.User != s.cfg.OwnerUserID {
		return "Only the owner can message the Resident.", nil
	}
	if !e.Direct {
		return "Use /stead resident message in your DM with the app; nothing was sent.", nil
	}
	h, ok := s.handler.(ResidentHandler)
	if !ok {
		return "No Resident in this profile.", nil
	}
	id, epoch, _, _, err := h.ResidentIngress(ctx)
	if err != nil {
		return "Resident state is unavailable; nothing was sent or queued.", nil
	}
	if id == "" {
		return "No Resident in this profile.", nil
	}
	if epoch == 0 || qp.ResidentEpoch != epoch {
		return "The Resident is off; nothing was sent or queued.", nil
	}
	qp.Event.NewConversation = id
	qp.Event.NewRouteID = newID()
	// No trailing slash: the DM root alias never moves to the Resident.
	qp.Event.NewAlias = e.Workspace + "/" + e.Channel
	return residentAnchorText, nil
}

// residentAnchored binds an accepted one-shot anchor as a reply-only Resident
// thread and queues its request as one derived message. It reports false, with
// no writes, when outbox row id does not anchor a Resident one-shot.
func residentAnchored(ctx context.Context, tx *sql.Tx, id, conversation, routeID, channel, ts string) (bool, error) {
	var seq, epoch int64
	var body string
	err := tx.QueryRowContext(ctx, `SELECT i.seq,i.body,i.resident_epoch FROM outbox o JOIN inbox i ON i.seq=o.inbox_seq WHERE o.id=? AND i.kind='command'`, id).Scan(&seq, &body, &epoch)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var command inbound
	if err = json.Unmarshal([]byte(body), &command); err != nil {
		return false, err
	}
	text, ok := residentBody(command.Text)
	if !ok || epoch == 0 {
		return false, nil
	}
	r := route{ID: routeID, Conversation: conversation, Channel: channel, Thread: ts, ReplyOnly: true, ResidentEpoch: epoch}
	if err = bindResidentTx(ctx, tx, command.Workspace+"/"+channel+"/"+ts, r); err != nil {
		return false, err
	}
	key := "resident/" + strconv.FormatInt(seq, 10)
	request := inbound{Kind: "message", EventID: key, Workspace: command.Workspace, User: command.User, Channel: channel, Thread: ts, TS: ts, Text: text, Direct: command.Direct}
	encoded, err := json.Marshal(request)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inbox(physical,body,kind,channel,thread,route_id,resident_epoch) VALUES(?,?,'message',?,?,?,?)`, command.Workspace+"/"+key, string(encoded), channel, ts, routeID, epoch)
	return true, err
}
