package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

// Models a provider loads after startup (agy on first use) join the catalog
// that image capture and models.list read.
func TestLoadedModelsJoinCatalog(t *testing.T) {
	var mu sync.Mutex
	var loaded []provider.Model
	e := &Engine{Models: toolImageCatalog(), LoadedModels: func() []provider.Model {
		mu.Lock()
		defer mu.Unlock()
		return loaded
	}}
	agy := Config{Provider: "agy", Model: "gemini-4-neon"}
	if e.newCellImages(agy).vision {
		t.Fatal("vision before the agy catalog loaded")
	}
	mu.Lock()
	loaded = []provider.Model{{Provider: "agy", ID: "gemini-4-neon", Name: "Gemini 4 Neon (agy)", ContextWindow: 1048576, Input: []string{"text", "image"}, Reasoning: true, ThinkingLevels: []string{"low", "high"}}}
	mu.Unlock()
	if !e.newCellImages(agy).vision {
		t.Fatal("loaded agy model has no image support")
	}
	raw, err := e.findModels(json.RawMessage(`{"query":"agy/gemini"}`))
	if err != nil {
		t.Fatal(err)
	}
	var found []provider.Model
	if err = json.Unmarshal(raw, &found); err != nil || len(found) != 1 || found[0].ContextWindow != 1048576 {
		t.Fatalf("models.search = %s, %v", raw, err)
	}
	if catalog := e.Catalog(); len(catalog) != 2 || len(e.Models) != 1 {
		t.Fatalf("catalog = %+v, startup models changed: %+v", catalog, e.Models)
	}
}

// A conversation whose saved model is loaded lazily (agy) gets that model's
// window on its first context build after a restart, while the home default
// is another model.
func TestPrepareModelSizesFirstBuildOfColdConversation(t *testing.T) {
	ctx := context.Background()
	e := modelSwitchEngine(t, reviewProvider(func(context.Context, provider.Request) (provider.Result, error) {
		return provider.Result{Text: "unused"}, nil
	}))
	e.Memory = compactionMemory(t)
	e.Models = []provider.Model{{Provider: "kimi-coding", ID: "k3", ContextWindow: 262144, Input: []string{"text"}}}
	var mu sync.Mutex
	var loaded []provider.Model
	var prepared []string
	e.LoadedModels = func() []provider.Model {
		mu.Lock()
		defer mu.Unlock()
		return loaded
	}
	e.PrepareModel = func(_ context.Context, providerName, model string) error {
		mu.Lock()
		defer mu.Unlock()
		prepared = append(prepared, providerName+"/"+model)
		if providerName == "openai-codex" {
			loaded = []provider.Model{{Provider: providerName, ID: model, ContextWindow: 50000, Input: []string{"text"}}}
		}
		return nil
	}
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Store.AppendBatch(ctx, id, []store.Message{{Role: "user", Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	assembly, err := e.Context.Build(ctx, id, "system")
	if err != nil {
		t.Fatal(err)
	}
	if got := assembly.Manifest.Budget.ContextTokens; got != 50000 {
		t.Fatalf("first build window = %d, want the loaded model's 50000", got)
	}
	if len(prepared) == 0 || prepared[0] != "openai-codex/gpt-6-astra" {
		t.Fatalf("prepared = %q", prepared)
	}
}

// A conversation on a model whose provider owns its context (agy) runs past
// Stead's budget without a summary request; manual compaction is refused.
func TestOwnedContextIsNeverCompacted(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []provider.Request
	e := modelSwitchEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, req)
		return provider.Result{Text: "ok"}, nil
	}))
	e.Memory = compactionMemory(t)
	e.Models = []provider.Model{{Provider: "openai-codex", ID: "gpt-6-astra", ContextWindow: 30000, Input: []string{"text"}, OwnsContext: true}}
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", ""); err != nil {
		t.Fatal(err)
	}
	var history []store.Message
	for i := 0; i < 20; i++ {
		history = append(history, store.Message{Role: "user", Text: strings.Repeat("u", 4000)}, store.Message{Role: "assistant", Text: strings.Repeat("a", 4000)})
	}
	if _, err = e.Store.AppendBatch(ctx, id, history); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "next"); err != nil {
		t.Fatal(err)
	}
	for _, req := range requests {
		if req.Purpose != "" {
			t.Fatalf("summary request sent: %+v", req.Purpose)
		}
	}
	if last := requests[len(requests)-1]; len(last.Messages) != 41 {
		t.Fatalf("model saw %d rows, want the whole history", len(last.Messages))
	}
	if _, err = e.requestCompaction(ctx, id, ""); !errors.Is(err, contextmanager.ErrNoCompaction) {
		t.Fatalf("manual compaction err = %v", err)
	}
}

// Switching an owned-context conversation to a compacting model compacts it;
// switching back stops compaction, and a request left pending on the
// compacting model neither fails the run nor reports a failure.
func TestOwnedContextModelSwitchRoundTrip(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var requests []provider.Request
	e := modelSwitchEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, req)
		if req.Purpose == "summary" {
			return provider.Result{Text: "SUMMARY"}, nil
		}
		return provider.Result{Text: "ok"}, nil
	}))
	e.Memory = compactionMemory(t)
	e.Models = []provider.Model{
		{Provider: "openai-codex", ID: "gpt-6-astra", ContextWindow: 30000, Input: []string{"text"}, OwnsContext: true},
		{Provider: "kimi-coding", ID: "k3", ContextWindow: 60000, Input: []string{"text"}},
	}
	if err := e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	id, err := e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", ""); err != nil {
		t.Fatal(err)
	}
	var history []store.Message
	for i := 0; i < 20; i++ {
		history = append(history, store.Message{Role: "user", Text: strings.Repeat("u", 4000)}, store.Message{Role: "assistant", Text: strings.Repeat("a", 4000)})
	}
	if _, err = e.Store.AppendBatch(ctx, id, history); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "next"); err != nil {
		t.Fatal(err)
	}
	// switch to a compacting model
	if err = e.SetConversationModel(ctx, id, "", "kimi-coding/k3", ""); err != nil {
		t.Fatal(err)
	}
	n := len(requests)
	if _, err = e.Respond(ctx, id, "after switch"); err != nil {
		t.Fatalf("respond on compacting model: %v", err)
	}
	summaries := 0
	for _, r := range requests[n:] {
		if r.Purpose == "summary" {
			summaries++
		}
	}
	last := requests[len(requests)-1]
	if summaries == 0 || len(last.Messages) >= 43 || !strings.Contains(last.System, "SUMMARY") {
		t.Fatalf("compacting model: summaries=%d rows=%d", summaries, len(last.Messages))
	}
	// pending manual compaction on k3, then switch back to owned
	if _, err = e.requestCompaction(ctx, id, ""); err != nil {
		t.Fatalf("request on k3: %v", err)
	}
	if err = e.SetConversationModel(ctx, id, "", "openai-codex/gpt-6-astra", ""); err != nil {
		t.Fatal(err)
	}
	n = len(requests)
	if _, err = e.Respond(ctx, id, "back"); err != nil {
		t.Fatalf("respond back on owned with stale pending: %v", err)
	}
	for _, r := range requests[n:] {
		if r.Purpose != "" {
			t.Fatalf("summary on owned model")
		}
	}
	last = requests[len(requests)-1]
	if !strings.Contains(last.System, "SUMMARY") {
		t.Fatal("owned model lost the summary of the compacted part")
	}
	status, err := e.CompactionStatus(ctx, id)
	if err != nil || status.Pending || status.Status != "idle" || status.LastError != "" {
		t.Fatalf("stale request status = %+v, %v", status, err)
	}
}
