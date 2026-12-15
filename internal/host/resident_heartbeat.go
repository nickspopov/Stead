package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/tasks"
)

// ErrStaleResident refuses a request that names another Resident or epoch.
var ErrStaleResident = errors.New("host: not the expected Resident epoch")

// ResidentHeartbeatRequest schedules a new heartbeat of Resident ID, which
// must be On at Epoch.
type ResidentHeartbeatRequest struct {
	RequestID, ID, Name, Prompt string
	Epoch                       int64
	Interval                    time.Duration
}

// ScheduleResidentHeartbeat creates an owner heartbeat of the Resident and
// returns its job ID. It starts no turn: the first occurrence is due after one
// interval and is admitted like any Resident heartbeat, skipped when missed or
// fenced. The job ID is derived from the request ID, so a retry, also after a
// restart, finds the job instead of creating another; that job is the only
// record of the request. The heartbeat has no destination and is the owner's
// (source user): the Resident's own job tools neither see nor change it.
func (h *Host) ScheduleResidentHeartbeat(ctx context.Context, req ResidentHeartbeatRequest) (string, error) {
	if h.Tasks == nil {
		return "", fmt.Errorf("%w: scheduler unavailable", ErrUnsupported)
	}
	switch {
	case !validRequestID(req.RequestID):
		return "", fmt.Errorf("%w: request_id must be 1-%d characters of [A-Za-z0-9._:-]", ErrInvalid, maxRequestID)
	case strings.TrimSpace(req.Name) == "" || len(req.Name) > 200 || !utf8.ValidString(req.Name):
		return "", fmt.Errorf("%w: name must be 1..200 bytes of text", ErrInvalid)
	case strings.TrimSpace(req.Prompt) == "" || len(req.Prompt) > MaxInputBytes || !utf8.ValidString(req.Prompt):
		return "", fmt.Errorf("%w: prompt must be nonempty UTF-8 up to %d bytes", ErrInvalid, MaxInputBytes)
	case req.Interval < localapi.ResidentHeartbeatMinSeconds*time.Second || req.Interval > localapi.ResidentHeartbeatMaxSeconds*time.Second:
		return "", fmt.Errorf("%w: interval_seconds must be %d..%d", ErrInvalid, localapi.ResidentHeartbeatMinSeconds, localapi.ResidentHeartbeatMaxSeconds)
	}
	id, err := h.Store.ResidentID(ctx)
	if err != nil {
		return "", err
	}
	if req.ID != id {
		return "", fmt.Errorf("%w: %q is not the Resident", ErrStaleResident, req.ID)
	}
	sum := sha256.Sum256([]byte("resident.heartbeat\x00" + req.RequestID))
	jobID := hex.EncodeToString(sum[:16])
	spec := tasks.JobSpec{Name: req.Name, Prompt: req.Prompt, ConversationID: id, Timezone: "UTC", Interval: req.Interval, Kind: "heartbeat", MissedPolicy: "skip", Source: "user"}
	durable := context.WithoutCancel(ctx)
	var created bool
	// A repeat answers its job in any mode; a new job commits before any stop begins.
	err = h.Engine.HoldResidentStop(func() (err error) {
		created, err = h.Tasks.ScheduleWithID(durable, jobID, spec, func() error {
			epoch, err := h.Engine.ResidentEpoch(durable, id)
			if err == nil && epoch != req.Epoch {
				err = fmt.Errorf("%w: the Resident is On at epoch %d, not %d", ErrStaleResident, epoch, req.Epoch)
			}
			return err
		})
		return err
	})
	if errors.Is(err, tasks.ErrJobConflict) {
		return "", fmt.Errorf("%w: request_id already used for another heartbeat", ErrConflict)
	}
	if err != nil {
		return "", err
	}
	if created {
		h.emitJob(id, jobID, "", "")
	}
	return jobID, nil
}
