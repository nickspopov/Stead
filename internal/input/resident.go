package input

import (
	"context"
	"errors"
)

// ErrResidentFenced reports that input stamped for one Resident epoch reached
// the engine after that epoch ended; it was not admitted or rerouted.
var ErrResidentFenced = errors.New("resident input fenced: its epoch is no longer on")

type residentEpochKey struct{}

// WithResidentEpoch records the Resident epoch the transport admitted the input
// for; the engine refuses the input unless the Resident is On at that epoch.
func WithResidentEpoch(ctx context.Context, epoch int64) context.Context {
	return context.WithValue(ctx, residentEpochKey{}, epoch)
}

// ResidentEpoch reports what WithResidentEpoch recorded; 0 when nothing was.
func ResidentEpoch(ctx context.Context) int64 {
	epoch, _ := ctx.Value(residentEpochKey{}).(int64)
	return epoch
}
