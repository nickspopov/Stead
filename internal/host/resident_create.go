package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
)

const CommandResidentCreate = "resident.create"

// ResidentCreateRequest creates the profile's Resident, On at epoch 1. The
// owner chooses the model: the home default is never used for the Resident.
type ResidentCreateRequest struct {
	RequestID, Name, Provider, Model, Thinking string
	Settings                                   store.ResidentSettings
}

// ResidentExistsError refuses a create while another Resident exists; it
// matches ErrConflict.
type ResidentExistsError struct{ ID string }

func (e *ResidentExistsError) Error() string        { return "host: a Resident already exists: " + e.ID }
func (e *ResidentExistsError) Is(target error) bool { return target == ErrConflict }

// CreateResident is CreateLocalConversation for the singleton Resident: the
// ID is allocated in a pending receipt before the store transaction, so a
// retry or receipt lookup after an interrupted create finds exactly that
// Resident. It starts no run, work, job or kernel.
func (h *Host) CreateResident(ctx context.Context, req ResidentCreateRequest) (Receipt, error) {
	if h.Engine.Sessions == nil {
		return Receipt{}, errors.New("host: session catalog unavailable")
	}
	if req.Provider == "" || req.Model == "" {
		return Receipt{}, fmt.Errorf("%w: the Resident needs an explicit provider and model", ErrInvalid)
	}
	sum := residentCreateDigest(req)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandResidentCreate, sum)
	if err != nil {
		return Receipt{}, err
	}
	durable := context.WithoutCancel(ctx)
	if r != nil && r.Status == ReceiptSettled {
		r.Duplicate = true
		return *r, nil
	}
	if r != nil {
		if _, err = h.Engine.Sessions.Get(durable, r.ConversationID); err == nil {
			return h.settleCreate(durable, *r), nil
		} else if !errors.Is(err, sessions.ErrNotFound) {
			return Receipt{}, err
		}
	} else {
		r = &Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandResidentCreate, ConversationID: newID(), Digest: sum, Name: req.Name, CreatedAt: time.Now().UTC()}
	}
	r.Status, r.Detail = ReceiptPending, ""
	if err = h.writeReceipt(durable, *r); err != nil {
		return Receipt{}, err
	}
	cwd, err := os.UserHomeDir()
	if err != nil {
		return Receipt{}, err
	}
	_, err = h.Engine.Sessions.CreateResident(durable, sessions.CreateOptions{ID: r.ConversationID, Name: r.Name, CWD: cwd, Provider: req.Provider, Model: req.Model, Thinking: req.Thinking}, req.Settings)
	if err != nil {
		if _, getErr := h.Engine.Sessions.Get(durable, r.ConversationID); getErr == nil {
			return h.settleCreate(durable, *r), nil
		} else if !errors.Is(getErr, sessions.ErrNotFound) {
			return *r, fmt.Errorf("%w: %v", ErrUnknown, errors.Join(err, getErr))
		}
		// An existing Resident explains any refusal, including the catalog's
		// taken name for a same-named Resident.
		var exists *ResidentExistsError
		if absent := h.residentAbsent(durable); errors.As(absent, &exists) {
			err = absent
		} else if errors.Is(err, sessions.ErrNameTaken) {
			err = fmt.Errorf("%w: %v", ErrConflict, err)
		} else {
			err = fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return Receipt{}, h.reject(durable, *r, err)
	}
	return h.settleCreate(durable, *r), nil
}

func residentCreateDigest(req ResidentCreateRequest) string {
	settings, _ := json.Marshal(req.Settings)
	return digest(CommandResidentCreate, req.Name, req.Provider, req.Model, req.Thinking, string(settings))
}

func (h *Host) residentAbsent(ctx context.Context) error {
	id, err := h.Store.ResidentID(ctx)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return &ResidentExistsError{ID: id}
}
