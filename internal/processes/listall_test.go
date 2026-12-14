package processes

import (
	"context"
	"testing"
)

func TestListRunningIncludesPersistentShellOfIdleOwner(t *testing.T) {
	s := openTest(t, Config{})
	ctx := context.Background()
	done, err := s.Start(ctx, "busy-root", "printf done", Options{})
	if err != nil {
		t.Fatal(err)
	}
	awaitTest(t, s, done)
	persistent, err := s.Start(ctx, "idle-root", "/bin/sleep 30", Options{Persistent: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = s.Kill(context.Background(), "idle-root", persistent.ID, 0) })
	running, err := s.ListRunning(ctx, 10)
	if err != nil || len(running) != 1 || running[0].ID != persistent.ID || !running[0].Persistent || running[0].OwnerID != "idle-root" {
		t.Fatalf("running list must hold only the persistent shell: %+v %v", running, err)
	}
	if bounded, err := s.ListRunning(ctx, 0); err != nil || len(bounded) != 0 {
		t.Fatalf("bounded %+v %v", bounded, err)
	}
}
