package engine

import (
	"context"
	"strings"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/store"
)

// ResidentInspectionPage is the fixed page size of inspection runs and folds.
const ResidentInspectionPage = 25

// ResidentFoldUsage is the recorded maintenance usage of one fold phase and
// model. Tokens sum only the calls that reported usage.
type ResidentFoldUsage struct {
	Phase string
	Model string
	foldUsage
}

// ResidentInspection is the owner's read-only view of the Resident. Context
// is the last accepted layout, nil before the first; FoldLevels counts its
// folds by level and FoldedThroughNS is the time of its boundary message.
type ResidentInspection struct {
	ID              string
	Status          ResidentControlStatus
	OnSinceNS       int64
	Activity        store.InspectionActivity
	Context         *contextmanager.Manifest
	FoldLevels      map[int]int
	FoldedThroughNS int64
	FoldUsage       []ResidentFoldUsage
	Prewarm         string
	PrewarmUsage    PrewarmUsage
	PrewarmNext     *time.Time
	PrewarmLimit    int
	PrewarmReason   string
	Runs            []store.InspectionRun
	RunsNext        int64
	Folds           []store.InspectionFold
	FoldsNext       int64
	// Accepted holds the fold records of the last accepted layout.
	Accepted map[int64]bool
}

// ResidentInspection reads the overview with the newest page of runs and
// folds. Like every inspection read it never builds context, calls a model
// or writes; it reads the same On, Stopping and Off.
func (e *Engine) ResidentInspection(ctx context.Context) (ResidentInspection, error) {
	in, err := e.residentInspectionBase(ctx)
	if err != nil {
		return in, err
	}
	state, err := e.Store.Resident(ctx, in.ID)
	if err != nil {
		return in, err
	}
	in.Status = e.residentStatus(in.ID, state)
	in.OnSinceNS = state.OnSinceNS
	if err = e.inspectPrewarm(ctx, state, &in); err != nil {
		return in, err
	}
	if in.Activity, err = e.Store.ResidentActivity(ctx, in.ID); err != nil {
		return in, err
	}
	if in.Context != nil {
		if in.FoldLevels, err = e.Store.FoldLevels(ctx, in.ID, in.Context.Folds); err != nil {
			return in, err
		}
		if through := in.Context.SummaryThrough; through > 0 {
			times, err := e.Store.MessageTimes(ctx, in.ID, []int64{through})
			if err != nil {
				return in, err
			}
			in.FoldedThroughNS = times[through]
		}
	}
	if in.FoldUsage, err = e.residentFoldUsage(ctx, in.ID); err != nil {
		return in, err
	}
	if in.Runs, in.RunsNext, err = e.Store.ResidentInspectionRuns(ctx, in.ID, 0, ResidentInspectionPage); err != nil {
		return in, err
	}
	in.Folds, in.FoldsNext, err = e.Store.ResidentInspectionFolds(ctx, in.ID, 0, ResidentInspectionPage)
	return in, err
}

// ResidentInspectionRuns reads the page of runs before cursor.
func (e *Engine) ResidentInspectionRuns(ctx context.Context, before int64) (ResidentInspection, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentInspection{}, err
	}
	in := ResidentInspection{ID: id}
	in.Runs, in.RunsNext, err = e.Store.ResidentInspectionRuns(ctx, id, before, ResidentInspectionPage)
	return in, err
}

// ResidentInspectionFolds reads the page of folds before cursor, marked
// against the last accepted layout.
func (e *Engine) ResidentInspectionFolds(ctx context.Context, before int64) (ResidentInspection, error) {
	in, err := e.residentInspectionBase(ctx)
	if err != nil {
		return in, err
	}
	in.Folds, in.FoldsNext, err = e.Store.ResidentInspectionFolds(ctx, in.ID, before, ResidentInspectionPage)
	return in, err
}

// residentInspectionBase reads the Resident and its last accepted manifest.
func (e *Engine) residentInspectionBase(ctx context.Context) (ResidentInspection, error) {
	id, err := e.Store.ResidentID(ctx)
	if err != nil {
		return ResidentInspection{}, err
	}
	in := ResidentInspection{ID: id, Accepted: map[int64]bool{}}
	if e.Context == nil {
		return in, ErrUnavailable
	}
	last, err := e.Context.LastManifest(ctx, id)
	if err != nil {
		return in, err
	}
	if last.BuiltNS > 0 {
		in.Context = &last
		for _, fold := range last.Folds {
			in.Accepted[fold] = true
		}
	}
	return in, nil
}

// residentFoldUsage reads the fold usage recorded by recordFoldUsage.
func (e *Engine) residentFoldUsage(ctx context.Context, id string) ([]ResidentFoldUsage, error) {
	prefix := "resident/fold-usage/" + id + "/"
	keys, err := e.Store.StateKeys(ctx, prefix)
	if err != nil {
		return nil, err
	}
	usage := []ResidentFoldUsage{}
	for _, key := range keys {
		phase, model, _ := strings.Cut(strings.TrimPrefix(key, prefix), "/")
		u := ResidentFoldUsage{Phase: phase, Model: model}
		if err = e.readContinual(ctx, key, &u.foldUsage); err != nil {
			return nil, err
		}
		usage = append(usage, u)
	}
	return usage, nil
}
