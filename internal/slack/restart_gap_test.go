package slack

import (
	"context"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

// gateProvider blocks the run whose input contains "background" until release closes.
type gateProvider struct {
	mu      sync.Mutex
	inputs  []string
	release chan struct{}
}

func (p *gateProvider) Complete(ctx context.Context, r provider.Request) (provider.Result, error) {
	last := r.Messages[len(r.Messages)-1].Text
	p.mu.Lock()
	p.inputs = append(p.inputs, last)
	p.mu.Unlock()
	if strings.Contains(last, "background") {
		select {
		case <-p.release:
		case <-ctx.Done():
			return provider.Result{}, ctx.Err()
		}
	}
	return provider.Result{Text: "answer"}, nil
}

func (p *gateProvider) count(text string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := 0
	for _, input := range p.inputs {
		if strings.Contains(input, text) {
			n++
		}
	}
	return n
}

// An owner message claimed while a background run holds the conversation gate
// must survive a stop in that window and run exactly once after the restart.
func TestClaimedInputWaitingForGateSurvivesStopAndRunsOnce(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	home := t.TempDir()
	mem, err := memory.Open(filepath.Join(home, "memory"))
	profileOK(t, err)
	profileOK(t, mem.Init(ctx))
	sk, err := skills.New(skills.Config{AgentHome: home})
	profileOK(t, err)
	db, err := store.Open(filepath.Join(home, "state.sqlite"))
	profileOK(t, err)
	t.Cleanup(func() { db.Close() })
	model := &gateProvider{release: make(chan struct{})}
	e := &engine.Engine{Store: db, Memory: mem, Skills: sk, MCP: mcp.New(home), Provider: model,
		Config: engine.Config{Provider: "fixture", Model: "fixture", System: "restart gap test", WorkingDirectory: home}}
	t.Cleanup(func() { e.Close() })
	profileOK(t, e.ConfigureContext())
	cfg := Config{BotToken: "test-bot-secret", AppToken: "test-app-secret", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(home, "slack.sqlite"), APIURL: apiFixture(t).URL + "/"}

	first, err := New(cfg, e)
	profileOK(t, err)
	r, err := first.resolve(ctx, event("route", "100", "", "route"))
	profileOK(t, err)
	background := make(chan error, 1)
	go func() { _, err := e.Respond(ctx, r.Conversation, "background work"); background <- err }()
	eventually(t, func() bool { return model.count("background") == 1 })

	runCtx, stop := context.WithCancel(ctx)
	stopped := make(chan error, 1)
	go func() { stopped <- first.foreground(runCtx) }()
	accept(t, first, event("q", "101", "", "owner question"))
	eventually(t, func() bool { return countState(t, first.ledger, "inbox", "running") == 1 })
	// Stop the service while the question waits for the gate.
	stop()
	<-stopped
	profileOK(t, first.Close())
	close(model.release)
	profileOK(t, <-background)
	if model.count("owner question") != 0 {
		t.Fatal("question reached the engine before the stop")
	}

	// A startup that opens the ledger and dies before reconciling must not lose it.
	interrupted, err := New(cfg, e)
	profileOK(t, err)
	profileOK(t, interrupted.Close())

	second, err := New(cfg, e)
	profileOK(t, err)
	profileOK(t, second.reconcile(ctx))
	if n := countState(t, second.ledger, "inbox", "pending"); n != 1 {
		t.Fatalf("pending inputs after interrupted startup = %d; want 1", n)
	}
	runCtx, stop = context.WithCancel(ctx)
	go func() { stopped <- second.foreground(runCtx) }()
	eventually(t, func() bool { return countState(t, second.ledger, "inbox", "done") == 1 })
	stop()
	<-stopped
	var posts int
	profileOK(t, second.ledger.db.QueryRow(`SELECT count(*) FROM outbox WHERE text='answer'`).Scan(&posts))
	profileOK(t, second.Close())
	if model.count("owner question") != 1 || posts != 1 {
		t.Fatalf("question runs=%d answers=%d, want 1/1", model.count("owner question"), posts)
	}

	// A later restart neither replays nor re-answers it, and an input interrupted
	// by an earlier restart (not found running by this open) stays interrupted.
	third, err := New(cfg, e)
	profileOK(t, err)
	defer third.Close()
	accept(t, third, event("old", "102", "", "historical question"))
	_, err = third.ledger.db.Exec(`UPDATE inbox SET state='interrupted' WHERE state='pending'`)
	profileOK(t, err)
	profileOK(t, third.reconcile(ctx))
	if n := countState(t, third.ledger, "inbox", "pending"); n != 0 || model.count("owner question") != 1 {
		t.Fatalf("second restart requeued %d inputs, runs=%d", n, model.count("owner question"))
	}
}
