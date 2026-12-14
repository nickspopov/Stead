package tasks

import (
	"context"
	"errors"
)

type BroadcastReceipt struct {
	RecipientID string     `json:"recipient_id"`
	Admission   *Admission `json:"admission,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// Broadcast sends render(recipient) to every family member; text bounds the unrendered body.
func (s *Service) Broadcast(ctx context.Context, sender, key, text string, render func(Agent) string) ([]BroadcastReceipt, error) {
	if key == "" || text == "" || len(text) > 16*1024 {
		return nil, errors.New("tasks: broadcast key and text 1..16KiB required")
	}
	family, err := s.Family(ctx, sender)
	if err != nil {
		return nil, err
	}
	out := make([]BroadcastReceipt, 0, len(family))
	for _, recipient := range family {
		receipt := BroadcastReceipt{RecipientID: recipient.ID}
		admission, err := s.Send(ctx, sender, recipient.ID, key, render(recipient))
		if err != nil {
			receipt.Error = err.Error()
		} else {
			receipt.Admission = &admission
		}
		out = append(out, receipt)
	}
	return out, nil
}
