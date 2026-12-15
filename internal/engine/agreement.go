package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/store"
)

const agreementPath = "AGREEMENT.md"

// agreementGuard refuses a memory write or delete of the root AGREEMENT.md,
// or of a case variant that aliases it on a case-insensitive volume, once the
// Resident has attached the Agreement, unless id is that Resident and it is On.
// Without a Resident or an attached Agreement the file is ordinary memory.
func (e *Engine) agreementGuard(ctx context.Context, id, method, path string) error {
	if !strings.EqualFold(path, agreementPath) {
		return nil
	}
	resident, err := e.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := e.Store.Resident(ctx, resident)
	if err != nil {
		return err
	}
	if !state.Settings.Agreement {
		return nil
	}
	if id != resident || state.Mode != store.ResidentOn {
		return fmt.Errorf("%s: %s is edited only by the active Resident", method, agreementPath)
	}
	if path != agreementPath {
		return fmt.Errorf("%s: the Agreement path is exactly %s", method, agreementPath)
	}
	return nil
}
