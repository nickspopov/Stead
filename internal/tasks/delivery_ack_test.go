package tasks

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestDeliveryAcknowledgementPersistenceFailureRetriesSaveNotTransport(t *testing.T) {
	ctx := context.Background()
	var deliveries atomic.Int32
	f := newFake()
	f.stopAll()
	s := openTest(t, f, func(config *Config) {
		config.Deliver = func(context.Context, Delivery) error { deliveries.Add(1); return nil }
	})
	if _, err := s.db.Exec(`CREATE TRIGGER fail_delivery_ack BEFORE UPDATE OF delivery_status ON work WHEN NEW.delivery_status='delivered' BEGIN SELECT RAISE(ABORT,'synthetic acknowledgement failure'); END`); err != nil {
		t.Fatal(err)
	}
	job, err := s.Schedule(ctx, JobSpec{Name: "first", Prompt: "steplimit", At: time.Now(), Timezone: "UTC", Destination: "transport"})
	if err != nil {
		t.Fatal(err)
	}
	start(t, s)
	eventually(t, func() bool { return s.LastError() != nil })
	if deliveries.Load() != 1 {
		t.Fatalf("transport redelivered during save retry %d", deliveries.Load())
	}
	if _, err = s.db.Exec(`DROP TRIGGER fail_delivery_ack`); err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		occurrences, err := s.Occurrences(ctx, job.ID)
		return err == nil && len(occurrences) == 1 && occurrences[0].DeliveryStatus == "delivered"
	})
	if deliveries.Load() != 1 {
		t.Fatal("transport effect repeated after DB recovery")
	}
	next, err := s.Schedule(ctx, JobSpec{Name: "second", Prompt: "steplimit", At: time.Now(), Timezone: "UTC", Destination: "transport"})
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, func() bool {
		occurrences, err := s.Occurrences(ctx, next.ID)
		return err == nil && len(occurrences) == 1 && occurrences[0].DeliveryStatus == "delivered"
	})
	if deliveries.Load() != 2 {
		t.Fatal("delivery worker died after transient DB error")
	}
}
