package engine

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

type gatedProvider struct {
	mu      sync.Mutex
	release map[string]chan struct{}
	started chan string
}

func (p *gatedProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	text := r.Messages[len(r.Messages)-1].Text
	p.mu.Lock()
	gate := p.release[text]
	p.mu.Unlock()
	if p.started != nil {
		p.started <- text
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	return provider.Result{Text: "done " + text}, nil
}

// A stop of run A racing with A finishing and B starting must cancel A or be
// rejected as stale; it must never cancel B.
func TestStopConversationNeverCancelsSuccessorRun(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	p := &gatedProvider{release: map[string]chan struct{}{}, started: make(chan string, 4)}
	e := &Engine{Store: db, Provider: p}
	t.Cleanup(func() { e.Close(); db.Close() })
	stale, stopped := 0, 0
	for i := 0; i < 200; i++ {
		id, err := e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release := make(chan struct{})
		p.mu.Lock()
		p.release["A"] = release
		p.mu.Unlock()
		aDone := make(chan error, 1)
		go func() {
			_, _, err := e.TryRespondInput(ctx, id, fmt.Sprintf("a-%d", i), "A")
			aDone <- err
		}()
		<-p.started
		runA, status, err := db.LatestRun(ctx, id)
		if err != nil || status != "running" {
			t.Fatal(runA, status, err)
		}
		var wg sync.WaitGroup
		var stopErr error
		wg.Add(2)
		go func() { defer wg.Done(); close(release) }()
		go func() {
			defer wg.Done()
			// Vary the interleaving: stop before, during and after A finishes.
			time.Sleep(time.Duration(i%25) * 40 * time.Microsecond)
			_, _, stopErr = e.StopConversation(ctx, id, runA)
		}()
		bDone := make(chan error, 1)
		go func() {
			// A task worker retries a busy or fenced admission.
			for {
				_, started, err := e.TryRespondInput(ctx, id, fmt.Sprintf("b-%d", i), "B")
				if started || err != nil {
					bDone <- err
					return
				}
			}
		}()
		wg.Wait()
		<-aDone
		<-p.started
		if err = <-bDone; err != nil {
			t.Fatalf("iteration %d: successor B failed: %v", i, err)
		}
		switch {
		case errors.Is(stopErr, ErrStaleRun):
			stale++
		case stopErr == nil:
			stopped++
		default:
			t.Fatal(stopErr)
		}
		runs, err := db.RecentRuns(ctx, id, 10)
		if err != nil || len(runs) != 2 {
			t.Fatalf("runs %+v %v", runs, err)
		}
		for _, run := range runs {
			if run.RunID != runA && run.Status != "completed" {
				t.Fatalf("iteration %d: successor run %s is %s (stop err %v)", i, run.RunID, run.Status, stopErr)
			}
		}
	}
	t.Logf("stopped %d, stale %d", stopped, stale)
}

func TestStopConversationFencesAdmissionAndIsStaleWhenIdle(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	e := &Engine{Store: db, Provider: &gatedProvider{release: map[string]chan struct{}{}}}
	t.Cleanup(func() { e.Close(); db.Close() })
	id, _ := e.StartConversation(ctx)
	if _, _, err = e.StopConversation(ctx, id, "missing"); !errors.Is(err, ErrStaleRun) {
		t.Fatalf("idle stop with expectation %v", err)
	}
	e.mu.Lock()
	e.stopping = map[string]int{id: 1}
	e.mu.Unlock()
	if _, started, err := e.TryRespondInput(ctx, id, "k", "x"); started || err != nil {
		t.Fatalf("fenced try admission started=%v err=%v", started, err)
	}
	if _, err = e.Respond(ctx, id, "x"); !errors.Is(err, ErrStopping) {
		t.Fatalf("fenced blocking admission %v", err)
	}
	if runs, _ := db.RecentRuns(ctx, id, 10); len(runs) != 0 {
		t.Fatalf("fenced admission created runs %+v", runs)
	}
	e.mu.Lock()
	delete(e.stopping, id)
	e.mu.Unlock()
	if _, _, err = e.StopConversation(ctx, id, ""); err != nil {
		t.Fatalf("unfenced idle stop %v", err)
	}
	if _, started, err := e.TryRespondInput(ctx, id, "k", "x"); !started || err != nil {
		t.Fatalf("admission after stop started=%v err=%v", started, err)
	}
}
