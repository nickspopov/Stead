package engine

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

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
