package tasks

import (
	"context"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestUnknownWorkKindFailsWithoutModelTurn(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	s := openTest(t, f, nil)
	admission, err := s.Enqueue(ctx, "conv", "retired", "unused", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE work SET kind='continual.refinement',prompt='' WHERE id=?`, admission.ID); err != nil {
		t.Fatal(err)
	}
	start(t, s)
	var status, reason string
	eventually(t, func() bool {
		return s.db.QueryRowContext(ctx, `SELECT status,error FROM work WHERE id=?`, admission.ID).Scan(&status, &reason) == nil && status == "failed"
	})
	if !strings.Contains(reason, "unsupported work kind continual.refinement") || f.count() != 0 {
		t.Fatalf("status %q error %q engine calls %d", status, reason, f.count())
	}
}
