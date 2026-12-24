package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/nickspopov/stead/internal/provider"
)

// nativeToolsKey is the record of a conversation's native tools: a list of
// provider.NativeTools names. It is a record of its own, because an earlier
// release reads the catalog of conversations strictly.
const nativeToolsKey = "native-tools/"

// NativeTools returns the tools of the claude CLI that the next run of id may
// use beside python_repl: none while its model is on another provider, where
// the stored list waits without effect.
func (e *Engine) NativeTools(ctx context.Context, id string) ([]string, error) {
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	return config.NativeTools, nil
}

// SetNativeTools replaces the list from the next run on; a run in progress
// keeps its tools.
func (e *Engine) SetNativeTools(ctx context.Context, id string, names []string) error {
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return err
	}
	return e.putNativeTools(ctx, id, config, names)
}

func (e *Engine) putNativeTools(ctx context.Context, id string, config Config, names []string) error {
	if err := checkNativeTools(config, names); err != nil {
		return err
	}
	unique := []string{}
	for _, name := range names {
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	data, err := json.Marshal(unique)
	if err != nil {
		return err
	}
	return e.Store.PutState(ctx, nativeToolsKey+id, data)
}

// ErrNativeTools is a list that a conversation cannot have.
var ErrNativeTools = errors.New("native_tools")

const maxNativeTools = 100

func checkNativeTools(config Config, names []string) error {
	if config.Provider != provider.ClaudeCLIProvider {
		return fmt.Errorf("%w need a conversation on %s, not %s/%s", ErrNativeTools, provider.ClaudeCLIProvider, config.Provider, config.Model)
	}
	if len(names) > maxNativeTools {
		return fmt.Errorf("%w: at most %d names", ErrNativeTools, maxNativeTools)
	}
	if err := provider.ValidateNativeTools(names); err != nil {
		return fmt.Errorf("%w: %v", ErrNativeTools, err)
	}
	return nil
}

func (e *Engine) loadNativeTools(ctx context.Context, id string) ([]string, error) {
	raw, err := e.Store.GetState(ctx, nativeToolsKey+id)
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var names []string
	if err = json.Unmarshal(raw, &names); err != nil {
		return nil, fmt.Errorf("native tools of the conversation: %w", err)
	}
	return names, nil
}
