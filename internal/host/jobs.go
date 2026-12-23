package host

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

const (
	CommandJobPause   = "job.pause"
	CommandJobResume  = "job.resume"
	CommandJobCancel  = "job.cancel"
	CommandRename     = "conversation.rename"
	CommandBackground = "conversation.background"

	// EventJobOccurred tells subscribers a job occurrence was admitted or finished.
	EventJobOccurred = "job.occurred"
)

type JobRequest struct{ RequestID, Type, JobID string }

// ControlJob pauses, resumes or cancels a schedule on the owner's behalf. Jobs
// are profile-wide, so the origin of the job's conversation does not matter.
// Cancel stops future and queued occurrences, not a running one.
func (h *Host) ControlJob(ctx context.Context, req JobRequest) (Receipt, error) {
	if h.Tasks == nil {
		return Receipt{}, fmt.Errorf("%w: scheduler unavailable", ErrUnsupported)
	}
	sum := digest(req.Type, req.JobID)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, req.Type, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	job, err := h.job(ctx, req.JobID)
	if err != nil {
		return Receipt{}, err
	}
	if req.Type != CommandJobPause && req.Type != CommandJobResume && req.Type != CommandJobCancel {
		return Receipt{}, fmt.Errorf("%w: unknown job command %q", ErrInvalid, req.Type)
	}
	if req.Type != CommandJobCancel && job.Cancelled {
		return Receipt{}, fmt.Errorf("%w: job is cancelled", ErrConflict)
	}
	// A Resident's schedules change only while it is On, committed before any stop begins.
	err = h.Engine.HoldResidentStop(func() error {
		if _, err := h.Engine.ResidentEpoch(ctx, job.ConversationID); err != nil {
			return err
		}
		switch req.Type {
		case CommandJobPause:
			return h.Tasks.PauseJob(ctx, job.ID)
		case CommandJobResume:
			return h.Tasks.ResumeJob(ctx, job.ID)
		}
		return h.Tasks.CancelJob(ctx, job.ID)
	})
	if err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: req.Type, ConversationID: job.ConversationID, Status: ReceiptSettled, Detail: "job " + job.ID, Digest: sum, CreatedAt: time.Now().UTC()}
	// Each action is idempotent: a lost receipt write is repaired by a same-ID retry.
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emitJob(job.ConversationID, job.ID, "", "")
	h.emit(job.ConversationID, "conversations") // what an idle goal waits for
	return receipt, nil
}

func (h *Host) job(ctx context.Context, id string) (tasks.Job, error) {
	jobs, err := h.Tasks.Jobs(ctx)
	if err != nil {
		return tasks.Job{}, err
	}
	for _, job := range jobs {
		if job.ID == id {
			return job, nil
		}
	}
	return tasks.Job{}, fmt.Errorf("%w: job", ErrNotFound)
}

// JobOccurred is tasks.Config.JobOccurred.
func (h *Host) JobOccurred(_ context.Context, o tasks.Occurrence) {
	h.emitJob(o.ConversationID, o.JobID, o.ID, o.Status)
}

func (h *Host) emitJob(conversation, job, occurrence, status string) {
	if h.Engine.Observer != nil {
		bg := false
		if conversation != "" {
			b, err := h.Store.ConversationBackground(context.Background(), conversation)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				bg = true
			} else {
				bg = b
			}
		}
		h.Engine.Observer.Observe(engine.Event{Kind: EventJobOccurred, ConversationID: conversation, JobID: job, OccurrenceID: occurrence, Status: status, Background: bg, At: time.Now().UTC()})
	}
}

type RenameRequest struct{ RequestID, ConversationID, Name string }

// RenameConversation renames a root in the session catalog. Child
// conversations are read-only here.
func (h *Host) RenameConversation(ctx context.Context, req RenameRequest) (Receipt, error) {
	sum := digest(CommandRename, req.ConversationID, req.Name)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandRename, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	}
	if h.Engine.Sessions == nil {
		return Receipt{}, fmt.Errorf("%w: session catalog unavailable", ErrUnsupported)
	}
	if _, err = h.Engine.Sessions.Rename(ctx, req.ConversationID, req.Name); err != nil {
		switch {
		case errors.Is(err, sessions.ErrNotFound):
			return Receipt{}, fmt.Errorf("%w: conversation is not in the session catalog", ErrUnsupported)
		case errors.Is(err, sessions.ErrNameTaken):
			return Receipt{}, fmt.Errorf("%w: %v", ErrConflict, err)
		case errors.Is(err, sessions.ErrInvalidName):
			return Receipt{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandRename, ConversationID: req.ConversationID, Status: ReceiptSettled, Name: req.Name, Digest: sum, CreatedAt: time.Now().UTC()}
	if err = h.writeReceipt(context.WithoutCancel(ctx), receipt); err != nil {
		return Receipt{}, err
	}
	h.emit(req.ConversationID, "conversations", "snapshot")
	return receipt, nil
}

type BackgroundRequest struct {
	RequestID, ConversationID string
	Background                bool
}

// SetConversationBackground toggles whether an ordinary root conversation is
// opted into Background. Children, archives and the Resident are refused.
func (h *Host) SetConversationBackground(ctx context.Context, req BackgroundRequest) (Receipt, error) {
	bgStr := "0"
	if req.Background {
		bgStr = "1"
	}
	sum := digest(CommandBackground, req.ConversationID, bgStr)
	h.mu.Lock()
	defer h.mu.Unlock()
	r, err := h.prior(ctx, req.RequestID, CommandBackground, sum)
	if err != nil {
		return Receipt{}, err
	}
	if r != nil {
		r.Duplicate = true
		return *r, nil
	}
	if _, err = h.requireRoot(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	}
	if resident, err := h.Store.IsResident(ctx, req.ConversationID); err != nil {
		return Receipt{}, err
	} else if resident {
		return Receipt{}, fmt.Errorf("%w: resident conversation cannot be moved to Background", ErrUnsupported)
	}
	durable := context.WithoutCancel(ctx)
	if !req.Background {
		// Leaving Background counts as seeing what happened in it. Failed jobs
		// are in the task database, so their part comes first: nothing shows yet.
		failed, err := h.failedJobs(ctx, req.ConversationID)
		if err != nil {
			return Receipt{}, err
		}
		background, err := h.Store.ConversationBackground(ctx, req.ConversationID)
		if err != nil {
			return Receipt{}, err
		}
		if background {
			if _, err = h.Store.MarkSeen(durable, req.ConversationID, store.Seen{FailedJob: failed[req.ConversationID]}); err != nil {
				return Receipt{}, err
			}
		}
	}
	if err = h.Store.SetConversationBackground(durable, req.ConversationID, req.Background); err != nil {
		return Receipt{}, err
	}
	receipt := Receipt{RequestID: req.RequestID, CommandID: newID(), Type: CommandBackground, ConversationID: req.ConversationID, Status: ReceiptSettled, Digest: sum, CreatedAt: time.Now().UTC()}
	if err = h.writeReceipt(durable, receipt); err != nil {
		return Receipt{}, err
	}
	if req.Background && h.Engine.Observer != nil {
		h.Engine.Observer.Observe(engine.Event{Kind: EventSnapshotInvalidate, ConversationID: req.ConversationID, Status: "background_enabled", Sections: []string{"conversations", "snapshot"}, At: time.Now().UTC()})
	} else {
		h.emit(req.ConversationID, "conversations", "snapshot")
	}
	return receipt, nil
}
