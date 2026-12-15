package tasks

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/store"
)

var hostSource = store.Source{Kind: "host", Event: "synthetic"}

// residentModes stands in for the store: "res" is the Resident, every other
// conversation is ordinary.
type residentModes struct {
	mu      sync.Mutex
	on      bool
	epoch   int64
	onSince int64
}

func (m *residentModes) set(on bool, epoch int64) {
	m.mu.Lock()
	if on && !m.on {
		m.onSince = time.Now().UnixNano()
	}
	m.on, m.epoch = on, epoch
	m.mu.Unlock()
}

func (m *residentModes) ResidentEpoch(_ context.Context, id string, scheduledNS int64) (int64, error) {
	if id != "res" {
		return 0, nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.on || scheduledNS != 0 && scheduledNS < m.onSince {
		return 0, fmt.Errorf("resident off: %w", ErrFenced)
	}
	return m.epoch, nil
}

// gateEngine checks the fence the way the engine does under its gate.
type gateEngine struct {
	*fakeEngine
	tasks *Service
}

func (e *gateEngine) Respond(ctx context.Context, conv, text string) (string, error) {
	if err := e.tasks.RequireCurrentFence(ctx, conv); err != nil {
		return "", err
	}
	return e.fakeEngine.Respond(ctx, conv, text)
}

func openFenced(t *testing.T) (*Service, *gateEngine, *residentModes) {
	t.Helper()
	modes := &residentModes{on: true, epoch: 1}
	engine := &gateEngine{fakeEngine: newFake()}
	s := openTest(t, engine.fakeEngine, func(c *Config) {
		c.Engine = engine
		c.ResidentEpoch = modes.ResidentEpoch
		c.ResolveDestination = func(context.Context, string) (string, error) { return "transport", nil }
	})
	engine.tasks = s
	return s, engine, modes
}

func workRow(t *testing.T, s *Service, id string) (status, errText, delivery string, notify int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT status,error,delivery_status,notify_parent FROM work WHERE id=?`, id).Scan(&status, &errText, &delivery, &notify); err != nil {
		t.Fatal(err)
	}
	return
}

func runOne(t *testing.T, s *Service) work {
	t.Helper()
	w, err := s.claim(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s.execute(context.Background(), w)
	return w
}

func TestFenceCancelsQueuedWorkQuietlyAndRefusesAdmission(t *testing.T) {
	ctx := context.Background()
	s, engine, modes := openFenced(t)
	queued, err := s.Enqueue(ctx, "res", "event-1", "synthetic event", hostSource)
	if err != nil {
		t.Fatal(err)
	}
	modes.set(false, 1)
	if err = s.FenceConversation(ctx, "res"); err != nil {
		t.Fatal(err)
	}
	if status, errText, delivery, _ := workRow(t, s, queued.ID); status != "cancelled" || errText != fencedError || delivery != "" {
		t.Fatalf("queued work %s %q %q", status, errText, delivery)
	}
	if _, err = s.Enqueue(ctx, "res", "event-2", "while off", hostSource); !errors.Is(err, ErrFenced) {
		t.Fatalf("enqueue while off: %v", err)
	}
	if again, err := s.Enqueue(ctx, "res", "event-1", "synthetic event", hostSource); err != nil || again.ID != queued.ID {
		t.Fatalf("receipt of earlier admission: %+v %v", again, err)
	}
	if _, err = s.Spawn(ctx, "res", "child", "work"); !errors.Is(err, ErrFenced) {
		t.Fatalf("spawn while off: %v", err)
	}
	if _, err = s.Enqueue(ctx, "other", "event-3", "ordinary", hostSource); err != nil {
		t.Fatal(err)
	}
	runOne(t, s)
	if engine.count() != 1 || engine.calls[0].conv != "other" {
		t.Fatalf("engine calls %+v", engine.calls)
	}
}

func TestStaleClaimIsCancelledWithoutDeliveryOrRequeue(t *testing.T) {
	ctx := context.Background()
	s, engine, modes := openFenced(t)
	a, err := s.Enqueue(ctx, "res", "event-1", "synthetic event", hostSource)
	if err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Off and On again while the claimed row waits before the engine gate.
	modes.set(false, 1)
	if err = s.FenceConversation(ctx, "res"); err != nil {
		t.Fatal(err)
	}
	if err = s.FenceConversation(ctx, "res"); err != nil {
		t.Fatal(err)
	}
	modes.set(true, 2)
	s.execute(ctx, w)
	if status, errText, delivery, _ := workRow(t, s, a.ID); status != "cancelled" || errText != fencedError || delivery != "" {
		t.Fatalf("stale claim %s %q %q", status, errText, delivery)
	}
	if _, err = s.claim(ctx); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("stale claim requeued: %v", err)
	}
	if _, err = s.claimDelivery(ctx); !errors.Is(err, sql.ErrNoRows) || engine.count() != 0 {
		t.Fatalf("delivery %v, engine calls %d", err, engine.count())
	}
	b, err := s.Enqueue(ctx, "res", "event-2", "new epoch", hostSource)
	if err != nil {
		t.Fatal(err)
	}
	runOne(t, s)
	if status, _, _, _ := workRow(t, s, b.ID); status != "completed" || engine.count() != 1 {
		t.Fatalf("new epoch work %s, calls %d", status, engine.count())
	}
}

func TestJobsDueWhileFencedAreSkippedWithoutBacklog(t *testing.T) {
	ctx := context.Background()
	s, engine, modes := openFenced(t)
	now := time.Now()
	job, err := s.Schedule(ctx, JobSpec{Name: "tick", Prompt: "tick", ConversationID: "res", Timezone: "UTC", Interval: time.Minute, At: now})
	if err != nil {
		t.Fatal(err)
	}
	modes.set(false, 1)
	for i := 0; i < 3; i++ {
		if err = s.admitDue(ctx, now.Add(time.Duration(i)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	modes.set(true, 2)
	if err = s.admitDue(ctx, now.Add(2*time.Minute+time.Second)); err != nil {
		t.Fatal(err)
	}
	occurrences, err := s.Occurrences(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(occurrences) != 3 {
		t.Fatalf("occurrences %+v", occurrences)
	}
	for _, o := range occurrences {
		if o.Status != "skipped" || o.Error != fencedError {
			t.Fatalf("occurrence while off %+v", o)
		}
	}
	if _, err = s.claim(ctx); !errors.Is(err, sql.ErrNoRows) || engine.count() != 0 {
		t.Fatalf("backlog after On: %v, calls %d", err, engine.count())
	}
	if err = s.admitDue(ctx, now.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runOne(t, s)
	if engine.count() != 1 {
		t.Fatalf("next occurrence after On: calls %d", engine.count())
	}
}

func TestChildOfEarlierEpochWakesNobody(t *testing.T) {
	ctx := context.Background()
	s, engine, modes := openFenced(t)
	old, err := s.Spawn(ctx, "res", "old", "old work")
	if err != nil {
		t.Fatal(err)
	}
	modes.set(false, 1)
	modes.set(true, 2)
	// The child spawned before Off finishes after On.
	runOne(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	var notified, notices int
	if err = s.db.QueryRow(`SELECT (SELECT notified FROM work WHERE conversation_id=?),(SELECT COUNT(*) FROM work WHERE conversation_id='res')`, old.ID).Scan(&notified, &notices); err != nil {
		t.Fatal(err)
	}
	if notified != 1 || notices != 0 {
		t.Fatalf("stale child notice: notified %d, parent rows %d", notified, notices)
	}
	if _, err = s.Send(ctx, old.ID, "res", "late", "late message"); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale child send: %v", err)
	}
	if _, err = s.Send(ctx, "res", old.ID, "again", "new request"); !errors.Is(err, ErrFenced) {
		t.Fatalf("new request to stale child: %v", err)
	}
	var oldRows int
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id=?`, old.ID).Scan(&oldRows); err != nil || oldRows != 1 {
		t.Fatalf("stale child work rows %d: %v", oldRows, err)
	}
	fresh, err := s.Spawn(ctx, "res", "fresh", "fresh work")
	if err != nil {
		t.Fatal(err)
	}
	runOne(t, s)
	if err = s.notifyParents(ctx); err != nil {
		t.Fatal(err)
	}
	if err = s.db.QueryRow(`SELECT COUNT(*) FROM work WHERE conversation_id='res' AND sender_id=?`, fresh.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if notices != 1 {
		t.Fatalf("parent notices %d, want only the fresh child's", notices)
	}
	if _, err = s.Send(ctx, fresh.ID, "res", "msg", "current message"); err != nil {
		t.Fatal(err)
	}
	children, err := s.Collect(ctx, "res")
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 2 || children[1].Name != "old" || children[1].Result != "answer:old work" {
		t.Fatalf("old child result not readable: %+v", children)
	}
	if engine.count() != 2 {
		t.Fatalf("engine calls %d", engine.count())
	}
}

func TestFencedResidentAbsorbsNoSteer(t *testing.T) {
	ctx := context.Background()
	s, _, modes := openFenced(t)
	a, err := s.EnqueueWithMode(ctx, "res", "event-1", "steer me", "steer", hostSource)
	if err != nil {
		t.Fatal(err)
	}
	modes.set(false, 1)
	absorbed, err := s.Steer(ctx, "res", func(string, string, store.Source) error {
		t.Fatal("fenced run absorbed input")
		return nil
	})
	if err != nil || absorbed {
		t.Fatalf("steer while fenced: %v %v", absorbed, err)
	}
	if status, _, _, _ := workRow(t, s, a.ID); status != "pending" {
		t.Fatalf("steer row %s", status)
	}
}

func TestResidentStaleWatchCannotObserve(t *testing.T) {
	ctx := t.Context()
	s, _, modes := openFenced(t)
	s.cfg.Observe = func(context.Context, WatchSpec) (string, error) { t.Fatal("stale watch ran"); return "", nil }
	now := time.Now()
	_, err := s.Schedule(ctx, JobSpec{Name: "watch", Kind: "watch", ConversationID: "res", Interval: time.Hour, At: now, Timezone: "UTC", Watch: &WatchSpec{Kind: "file", Target: t.TempDir() + "/test"}})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.admitDue(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	w, err := s.claim(ctx)
	if err != nil {
		t.Fatal(err)
	}
	modes.set(true, 2)
	s.execute(ctx, w)
	if status, _, delivery, _ := workRow(t, s, w.id); status != "cancelled" || delivery != "" {
		t.Fatal(status, delivery)
	}
}

func TestJobsDueWhileOffNeverRunAfterReenable(t *testing.T) {
	ctx := context.Background()
	s, engine, modes := openFenced(t)
	s.cfg.Observe = func(context.Context, WatchSpec) (string, error) {
		t.Fatal("watch due while off observed")
		return "", nil
	}
	now := time.Now()
	modes.set(false, 1)
	specs := []JobSpec{
		{Name: "watch", Kind: "watch", ConversationID: "res", Interval: time.Hour, At: now, Timezone: "UTC", Watch: &WatchSpec{Kind: "file", Target: t.TempDir() + "/test"}},
		{Name: "interval", Prompt: "tick", ConversationID: "res", Timezone: "UTC", Interval: time.Minute, At: now},
		{Name: "neighbour", Prompt: "neighbour deadline", ConversationID: "other", Timezone: "UTC", At: now},
	}
	// More missed deadlines than one poll admits.
	for i := range 300 {
		specs = append(specs, JobSpec{Name: fmt.Sprintf("deadline-%d", i), Prompt: "deadline", ConversationID: "res", Timezone: "UTC", At: now})
	}
	var interval Job
	for _, spec := range specs {
		job, err := s.Schedule(ctx, spec)
		if err != nil {
			t.Fatal(err)
		}
		if spec.Name == "interval" {
			interval = job
		}
	}
	// Re-enable with no poll while Off or at the transition.
	modes.set(true, 2)
	for range 2 {
		if err := s.admitDue(ctx, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	var skipped, other int
	if err := s.db.QueryRow(`SELECT COUNT(CASE WHEN status='skipped' AND error=? THEN 1 END),COUNT(CASE WHEN status<>'skipped' THEN 1 END) FROM work WHERE conversation_id='res'`, fencedError).Scan(&skipped, &other); err != nil {
		t.Fatal(err)
	}
	if skipped != 302 || other != 0 {
		t.Fatalf("resident occurrences: skipped %d, other %d", skipped, other)
	}
	runOne(t, s)
	if _, err := s.claim(ctx); !errors.Is(err, sql.ErrNoRows) || engine.count() != 1 || engine.calls[0].conv != "other" {
		t.Fatalf("after re-enable: %v, calls %+v", err, engine.calls)
	}
	// The interval keeps its phase: its next occurrence, due after On, runs on time.
	if err := s.admitDue(ctx, interval.Next.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	runOne(t, s)
	if engine.count() != 2 || engine.calls[1].conv != "res" {
		t.Fatalf("on-time interval after re-enable: calls %+v", engine.calls)
	}
}
