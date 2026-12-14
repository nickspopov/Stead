package processes

import (
	"context"
	"testing"
)

func TestListAllIncludesPersistentShellOfIdleOwner(t *testing.T) {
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
	all, err := s.ListAll(ctx, 10)
	if err != nil || len(all) != 2 {
		t.Fatalf("list %+v %v", all, err)
	}
	if all[0].ID != persistent.ID || !all[0].Persistent || !all[0].Running || all[0].OwnerID != "idle-root" || all[1].ID != done.ID {
		t.Fatalf("running persistent shell must come first: %+v", all)
	}
	if running, err := s.ListRunning(ctx, 10); err != nil || len(running) != 1 || running[0].ID != persistent.ID {
		t.Fatalf("running list must exclude completed shells: %+v %v", running, err)
	}
	if bounded, err := s.ListAll(ctx, 1); err != nil || len(bounded) != 1 || bounded[0].ID != persistent.ID {
		t.Fatalf("bounded %+v %v", bounded, err)
	}
}
