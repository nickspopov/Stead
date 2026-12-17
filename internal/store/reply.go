package store

import (
	"context"
	"errors"
	"fmt"
)

// replyableMessage selects, in a query on messages, the agent prose rows an
// owner input of an ordinary conversation may reply to: the assistant text
// rows the transcript shows as words (not a tool call, not blank).
const replyableMessage = `role='assistant' AND tool_call_id='' AND trim(text, ' '||char(9,10,13)) <> ''`

// InputReplyTarget resolves the reply_to key of an owner input to
// conversation id after one Resident check: in the Resident a Chat item
// (ResidentReplyTarget, which never accepts m:), elsewhere an agent prose
// message m:<message id> by a point lookup. ErrNotFound when it names none.
func (s *Store) InputReplyTarget(ctx context.Context, id, key string) (ReplyTarget, error) {
	resident, err := s.IsResident(ctx, id)
	if err != nil {
		return ReplyTarget{}, err
	}
	if resident {
		return s.ResidentReplyTarget(ctx, id, key)
	}
	return s.ordinaryReplyTarget(ctx, id, key)
}

// ordinaryReplyTarget resolves m:<message id> to agent prose of id. The
// caller has established that id is not the Resident.
func (s *Store) ordinaryReplyTarget(ctx context.Context, id, key string) (ReplyTarget, error) {
	if kind, _, _ := chatKey(key); kind != "m" {
		return ReplyTarget{}, fmt.Errorf("reply target %q: %w", key, ErrNotFound)
	}
	return replyTarget(ctx, s.db, id, key)
}

// ReplyQuotes resolves the reply keys of owner rows of the ordinary
// conversation id to the quotes a transcript shows above them: author agent,
// an Excerpt of QuoteRunes, Missing when a key no longer names a reply
// target. One point lookup per distinct key; nothing for the Resident.
func (s *Store) ReplyQuotes(ctx context.Context, id string, keys []string) (map[string]ResidentChatQuote, error) {
	out := map[string]ResidentChatQuote{}
	if len(keys) == 0 {
		return out, nil
	}
	resident, err := s.IsResident(ctx, id)
	if err != nil || resident {
		return out, err
	}
	for _, key := range keys {
		if _, done := out[key]; done {
			continue
		}
		q := ResidentChatQuote{Key: key, Author: "agent"}
		target, err := s.ordinaryReplyTarget(ctx, id, key)
		switch {
		case errors.Is(err, ErrNotFound):
			q.Missing = true
		case err != nil:
			return nil, fmt.Errorf("reply quotes: %w", err)
		default:
			q.Text = Excerpt(target.Text, QuoteRunes)
		}
		out[key] = q
	}
	return out, nil
}
