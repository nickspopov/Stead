package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

type InstructionSnapshot struct {
	Text     string `json:"text"`
	Revision string `json:"revision"`
}

// PromptSnapshot reads both agent-shared and current-session instructions exactly
// once while holding the service lock. Inject the returned text as one immutable
// context item; its hash covers only the rendered prompt entries, so changes to
// other entry kinds leave the system prompt byte-identical.
// Global means shared within the injected StateStore home, never all agent homes.
func (s *Service) PromptSnapshot(ctx context.Context, sessionID string) (InstructionSnapshot, error) {
	local, err := s.View(sessionID, false)
	if err != nil {
		return InstructionSnapshot{}, err
	}
	global, err := s.View(sessionID, true)
	if err != nil {
		return InstructionSnapshot{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, v := range []*View{global, local} {
		d, _, err := v.readEntries(ctx)
		if err != nil {
			return InstructionSnapshot{}, err
		}
		scope := "session-local"
		if v.global {
			scope = "agent-shared"
		}
		for _, e := range d.Entries {
			if e.Kind == Prompt {
				fmt.Fprintf(&b, "\n### %s instruction: %s [%s]\n%s\n", scope, e.Title, e.ID, e.Content)
			}
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return InstructionSnapshot{Text: b.String(), Revision: hex.EncodeToString(sum[:])}, nil
}
func (s *Service) Prompt(ctx context.Context, sessionID string) (string, error) {
	snapshot, err := s.PromptSnapshot(ctx, sessionID)
	return snapshot.Text, err
}
