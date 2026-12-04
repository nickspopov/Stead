package slack

import (
	"context"
	"testing"
)

type receiptsTestHandler struct{ *recoverableTestHandler }

func (h *receiptsTestHandler) InputReceipt(_ context.Context, key string) (string, string, error) {
	if _, ok := h.results[key]; ok {
		return "completed", "", nil
	}
	return "unknown", "", nil
}

// Regression: a peer turn the engine completed before a restart is recovered
// under the same durable input key, not requeued and run again.
func TestCompletedPeerTurnRecoversUnderTheSameKey(t *testing.T) {
	base := &testHandler{}
	s := newTestService(t, base, apiFixture(t).URL+"/")
	h := &recoverableTestHandler{testHandler: base, results: make(map[string]string)}
	s.handler = &receiptsTestHandler{h}
	ctx := context.Background()
	e := event("e1", "100", "", "one")
	e.User = "UPEER"
	accept(t, s, e)
	r, _ := s.resolve(ctx, e)
	q, _ := s.ledger.next(ctx, false)
	if _, err := s.ledger.claim(ctx, q, r); err != nil {
		t.Fatal(err)
	}
	key := s.ledger.inputID(q.Seq)
	answer, err := h.RespondInput(ctx, r.Conversation, key, e.Text)
	if err != nil {
		t.Fatal(err)
	}
	// Restart after the engine committed its final, before the ledger finished.
	if err = s.ledger.close(); err != nil {
		t.Fatal(err)
	}
	if s.ledger, err = openLedger(s.cfg.DBPath); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err = s.reconcile(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	var text string
	if err = s.ledger.db.QueryRow(`SELECT count(*),text FROM outbox`).Scan(&n, &text); err != nil {
		t.Fatal(err)
	}
	if countState(t, s.ledger, "inbox", "pending") != 0 || n != 1 || text != answer || len(base.calls) != 1 || countState(t, s.ledger, "inbox", "done") != 1 {
		t.Fatalf("peer turn requeued or lost: outbox=%d answer=%q calls=%v", n, text, base.calls)
	}
}
