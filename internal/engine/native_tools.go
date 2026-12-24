package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/nickspopov/stead/internal/provider"
)

// nativeToolsKey is the record of a conversation's native tools: a list of
// provider.NativeTools names. It is a record of its own, because an earlier
// release reads the catalog of conversations strictly.
const nativeToolsKey = "native-tools/"

// SetNativeTool turns one tool on or off in the list from the next run on; a
// run in progress keeps its tools. The states, such as a receipt, commit with
// it. The caller serializes changes.
func (e *Engine) SetNativeTool(ctx context.Context, id, name string, on bool, with map[string]json.RawMessage) error {
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return err
	}
	var added []string
	names := slices.DeleteFunc(slices.Clone(config.NativeTools), func(n string) bool { return n == name })
	if on {
		added = []string{name}
		names = append(names, name)
	}
	// Only the new name is checked: a stored one that is refused since must
	// not keep the owner from turning tools off.
	if err = checkNativeTools(config.Provider, config.Model, added); err != nil {
		return err
	}
	if on && len(names) > maxNativeTools {
		return fmt.Errorf("%w: at most %d names", ErrNativeTools, maxNativeTools)
	}
	data, err := json.Marshal(append([]string{}, names...))
	if err != nil {
		return err
	}
	states := map[string]json.RawMessage{nativeToolsKey + id: data}
	maps.Copy(states, with)
	// It refuses a conversation that was deleted meanwhile.
	_, err = e.Store.AppendBatchStates(ctx, id, nil, states)
	return err
}

// NativeToolsState is the state that gives the conversation id the list; a new
// conversation can be created with it.
func NativeToolsState(id, providerName, model string, names []string) (map[string]json.RawMessage, error) {
	if err := checkNativeTools(providerName, model, names); err != nil {
		return nil, err
	}
	unique := []string{}
	for _, name := range names {
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	data, err := json.Marshal(unique)
	return map[string]json.RawMessage{nativeToolsKey + id: data}, err
}

// ErrNativeTools is a list that a conversation cannot have.
var ErrNativeTools = errors.New("native_tools")

const maxNativeTools = 100

func checkNativeTools(providerName, model string, names []string) error {
	if providerName != provider.ClaudeCLIProvider {
		return fmt.Errorf("%w need a conversation on %s, not %s/%s", ErrNativeTools, provider.ClaudeCLIProvider, providerName, model)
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
