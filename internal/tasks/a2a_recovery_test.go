package tasks

import (
	"context"
	"testing"
)

func TestA2AKindQueuedRestartAndUnknownClaimRecovery(t *testing.T) {
	ctx := context.Background()
	fake := newFake()
	s := openTest(t, fake, nil)
	child, err := s.Spawn(ctx, "root", "child", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`UPDATE work SET status='completed'`); err != nil {
		t.Fatal(err)
	}
	first, err := s.Send(ctx, "root", child.ID, "first", "message one")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Send(ctx, "root", child.ID, "second", "message two")
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := s.claim(ctx)
	if err != nil || claimed.kind != "a2a" {
		t.Fatalf("claim %+v %v", claimed, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	if err = recovered.Start(ctx); err != nil {
		t.Fatal(err)
	}
	// Unknown first effect is not replayed; queued second still uses model path.
	eventually(t, func() bool { a, e := recovered.Admission(ctx, second.ID); return e == nil && a.Status == "completed" })
	unknown, err := recovered.Admission(ctx, first.ID)
	if err != nil || unknown.Status != "interrupted" {
		t.Fatalf("unknown claim replayed %+v %v", unknown, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	for _, call := range fake.calls {
		if call.text == "message one" {
			t.Fatal("unknown A2A effect replayed")
		}
	}
	if len(fake.calls) == 0 {
		t.Fatal("queued A2A was not dispatched as model work")
	}
}
