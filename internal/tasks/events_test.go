package tasks

import (
	"context"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestHostEventAdmissionUsesDurableReceipt(t *testing.T) {
	ctx := context.Background()
	fake := newFake()
	s := openTest(t, fake, nil)
	first, err := s.Enqueue(ctx, "root", "shell:completion:1", "synthetic completion", store.Source{})
	if err != nil {
		t.Fatal(err)
	}
	again, err := s.Enqueue(ctx, "root", "shell:completion:1", "synthetic completion", store.Source{})
	if err != nil || first.ID != again.ID {
		t.Fatalf("dedup %+v %v", again, err)
	}
	if _, err = s.Enqueue(ctx, "root", "shell:completion:1", "different", store.Source{}); err == nil {
		t.Fatal("event collision accepted")
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.execute(ctx, w)
	settled, err := s.Enqueue(ctx, "root", "shell:completion:1", "synthetic completion", store.Source{})
	if err != nil || settled.Status != "completed" || fake.count() != 1 {
		t.Fatalf("receipt %+v %v", settled, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	settled, err = reopened.Enqueue(ctx, "root", "shell:completion:1", "synthetic completion", store.Source{})
	if err != nil || settled.Status != "completed" || settled.ID != first.ID {
		t.Fatalf("restart receipt %+v %v", settled, err)
	}
}
