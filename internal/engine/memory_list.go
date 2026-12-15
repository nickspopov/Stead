package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

func (e *Engine) memoryListCapability(ctx context.Context, args json.RawMessage) (json.RawMessage, error) {
	// Check exact names as well as types: encoding/json's struct matching would
	// otherwise accept "Dir" as an alias of the documented "dir" argument.
	var fields map[string]json.RawMessage
	if err := strictHarnessJSON(args, &fields); err != nil {
		return nil, argumentError{err}
	}
	dir := ""
	for name, raw := range fields {
		if name != "dir" {
			return nil, fmt.Errorf("unknown memory.list argument %q", name)
		}
		var value *string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, argumentError{err}
		}
		if value == nil {
			return nil, errors.New("memory.list dir must be a string")
		}
		dir = *value
	}
	if e.Memory == nil {
		return nil, errors.New("memory unavailable")
	}
	revision, _ := ctx.Value(memoryRevisionKey{}).(string)
	if revision == "" {
		snapshot, err := e.Memory.Snapshot(ctx)
		if err != nil {
			return nil, err
		}
		revision = snapshot.Revision
	}
	listing, err := e.Memory.ListAt(ctx, revision, dir)
	if err != nil {
		return nil, err
	}
	return json.Marshal(listing)
}
