package engine

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/tasks"
)

// recentEngine has the default idle times and room for count kernels.
func recentEngine(t *testing.T, count int) (*Engine, context.Context) {
	t.Helper()
	e, ctx := lifecycleEngine(t)
	e.Config.MaxKernels, e.Config.KernelIdleTimeout = count, 0
	service, err := tasks.Open(tasks.Config{Path: filepath.Join(t.TempDir(), "tasks.sqlite"), Engine: e})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { service.Close() })
	e.Tasks = service
	e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	return e, ctx
}

func requireEvicted(t *testing.T, ctx context.Context, e *Engine, ids []string, want ...string) {
	t.Helper()
	if _, err := e.EvictIdleKernels(ctx); err != nil {
		t.Fatal(err)
	}
	var evicted []string
	for _, id := range ids {
		if !lifecycleResident(e, id) {
			evicted = append(evicted, id)
		}
	}
	if !slices.Equal(evicted, want) {
		t.Fatalf("evicted %v, want %v", evicted, want)
	}
}

func TestRecentKernelsOutliveABreak(t *testing.T) {
	e, ctx := recentEngine(t, RecentKernels+2)
	var ids []string
	for i := range RecentKernels + 2 {
		id := fmt.Sprintf("root-%02d", i)
		ids = append(ids, id)
		lifecycleCell(t, ctx, e, id, "value = 1")
		lifecycleAge(e, id, time.Hour+time.Duration(i)*time.Minute)
	}
	// A running conversation is not idle: it neither goes nor takes a place.
	busy := e.get(ids[0])
	busy.gate <- struct{}{}
	_, err := e.EvictIdleKernels(ctx)
	<-busy.gate
	if err != nil || !lifecycleResident(e, ids[RecentKernels]) || lifecycleResident(e, ids[RecentKernels+1]) {
		t.Fatalf("a running conversation took a place: %v", err)
	}
	requireEvicted(t, ctx, e, ids, ids[RecentKernels], ids[RecentKernels+1])

	lifecycleAge(e, ids[3], RecentKernelIdleTimeout-time.Minute)
	requireEvicted(t, ctx, e, ids, ids[RecentKernels], ids[RecentKernels+1])
	lifecycleAge(e, ids[3], RecentKernelIdleTimeout+time.Second)
	requireEvicted(t, ctx, e, ids, ids[3], ids[RecentKernels], ids[RecentKernels+1])
}

func TestSubagentKernelsTakeNoRecentPlace(t *testing.T) {
	e, ctx := recentEngine(t, 3)
	parent, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	child, err := e.Tasks.Spawn(ctx, parent, "worker", "work")
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{parent, child.ID}
	for _, id := range ids {
		lifecycleCell(t, ctx, e, id, "value = 1")
	}
	lifecycleAge(e, parent, 2*time.Hour)
	lifecycleAge(e, child.ID, 29*time.Minute)
	requireEvicted(t, ctx, e, ids)
	lifecycleAge(e, child.ID, 31*time.Minute)
	requireEvicted(t, ctx, e, ids, child.ID)
}

func TestExplicitIdleTimeAppliesToEveryKernel(t *testing.T) {
	for _, limit := range []time.Duration{time.Minute, 6 * time.Hour} {
		e, ctx := recentEngine(t, 2)
		e.Config.KernelIdleTimeout = limit
		ids := []string{"kept", "old"}
		for _, id := range ids {
			lifecycleCell(t, ctx, e, id, "value = 1")
		}
		lifecycleAge(e, "kept", limit-10*time.Second)
		lifecycleAge(e, "old", limit+10*time.Second)
		requireEvicted(t, ctx, e, ids, "old")
	}
}
