package apiserver

import (
	"errors"
	"net/http"
	"slices"
	"strconv"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func (s *server) residentInspection(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	query := r.URL.Query()
	runs, folds := query.Has("runs_before"), query.Has("folds_before")
	if runs && folds {
		return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, "give at most one of runs_before and folds_before")
	}
	var before int64
	if runs || folds {
		var err error
		raw := query.Get("runs_before") + query.Get("folds_before")
		if before, err = strconv.ParseInt(raw, 10, 64); err != nil || before <= 0 {
			return apiError(http.StatusBadRequest, localapi.CodeInvalidRequest, "a page cursor must be a positive integer from next_before")
		}
	}
	var in engine.ResidentInspection
	var err error
	switch {
	case runs:
		in, err = s.Engine.ResidentInspectionRuns(ctx, before)
	case folds:
		in, err = s.Engine.ResidentInspectionFolds(ctx, before)
	default:
		in, err = s.Engine.ResidentInspection(ctx)
	}
	if errors.Is(err, store.ErrNotFound) && in.ID == "" {
		e := apiError(http.StatusNotFound, localapi.CodeNotFound, "no Resident in this profile")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNoResident}
		return e
	}
	if err != nil {
		return engineError(err)
	}
	out := localapi.ResidentInspection{ResidentID: in.ID}
	if runs || !folds {
		out.Runs = inspectionRuns(in)
	}
	if folds || !runs {
		out.Folds = inspectionFolds(in)
	}
	if runs || folds {
		return writeJSON(w, http.StatusOK, out)
	}
	out.Lifecycle = &localapi.InspectionLifecycle{Mode: in.Status.Mode, Epoch: in.Status.Epoch, OnSince: nsTime(in.OnSinceNS), Finishing: in.Status.Finishing, Error: in.Status.Error}
	a := in.Activity
	out.Activity = &localapi.InspectionActivity{}
	if a.LastRun != nil {
		out.Activity.LastRun = &localapi.InspectionRunMark{RunID: a.LastRun.RunID, Status: a.LastRun.Status, StartedAt: nsTime(a.LastRun.StartedNS), FinishedAt: nsTime(a.LastRun.FinishedNS)}
	}
	if a.LastInput != nil {
		input := inspectionInput(*a.LastInput)
		out.Activity.LastInput = &input
	}
	if a.LastAction != nil {
		action := inspectionAction(*a.LastAction)
		out.Activity.LastAction = &action
	}
	if m := in.Context; m != nil {
		b := m.Budget
		c := &localapi.InspectionContext{BuiltAt: nsTime(m.BuiltNS), MemorySHA: m.MemorySHA, PromptVersion: m.PromptVersion, HistoryCount: len(m.HistoryIDs),
			Folds: []localapi.InspectionLevelCount{}, Spans: []localapi.InspectionSpan{}, OwnerAt: nsTime(m.OwnerNS), TurnAt: nsTime(m.TurnNS),
			Budget: localapi.InspectionBudget{ContextTokens: b.ContextTokens, ReservedOutputTokens: b.ReservedOutputTokens, SafetyTokens: b.SafetyTokens, InputLimit: b.InputLimit,
				EstimatedInputTokens: b.EstimatedInputTokens, EstimateBasis: b.EstimateBasis, ByteInputTokens: b.ByteInputTokens, MediaTokens: b.MediaTokens}}
		if len(m.HistoryIDs) > 0 {
			c.HistoryFirstID, c.HistoryLastID = m.HistoryIDs[0], m.HistoryIDs[len(m.HistoryIDs)-1]
		}
		if m.SummaryThrough > 0 {
			c.FoldedThrough = &localapi.InspectionPoint{MessageID: m.SummaryThrough, At: nsTime(in.FoldedThroughNS)}
		}
		for level, n := range in.FoldLevels {
			c.Folds = append(c.Folds, localapi.InspectionLevelCount{Level: level, Count: n})
		}
		for _, span := range in.Spans {
			item := localapi.InspectionSpan{Kind: "messages", FromID: span.FromID, ThroughID: span.ThroughID, Messages: span.Messages, FoldID: span.Fold, Level: span.Level}
			if span.Fold != 0 {
				item.Kind = "fold"
			}
			c.Spans = append(c.Spans, item)
		}
		slices.SortFunc(c.Folds, func(x, y localapi.InspectionLevelCount) int { return x.Level - y.Level })
		out.Context = c
	}
	p := in.PrewarmUsage
	out.Maintenance = &localapi.InspectionMaintenance{Prewarm: in.Prewarm, PrewarmNext: in.PrewarmNext, PrewarmLimit: in.PrewarmLimit, PrewarmReason: in.PrewarmReason,
		PrewarmUsage: localapi.InspectionPrewarmUsage{Day: p.Day, Attempts: p.Attempts, Hits: p.Hits, Errors: p.Errors, Cancelled: p.Cancelled, UnknownUsage: p.UnknownUsage,
			Input: p.Input, CacheRead: p.CacheRead, CacheWrite: p.CacheWrite, Output: p.Output, LastAt: p.LastAt, LastOutcome: p.LastOutcome},
		FoldUsage: []localapi.InspectionFoldUsage{}}
	for _, u := range in.FoldUsage {
		item := localapi.InspectionFoldUsage{Phase: u.Phase, Model: u.Model, Calls: u.Calls, Errors: u.Errors, Cancelled: u.Cancelled, UnknownUsage: u.UnknownUsage,
			ReportedCalls: u.Calls - u.UnknownUsage, DurationNS: u.DurationNS}
		if item.ReportedCalls > 0 {
			t := u.Tokens
			item.Tokens = &localapi.InspectionTokens{Input: t.Input, Output: t.Output, Total: t.TotalTokens, CacheRead: t.CacheRead, CacheWrite: t.CacheWrite}
		}
		out.Maintenance.FoldUsage = append(out.Maintenance.FoldUsage, item)
	}
	return writeJSON(w, http.StatusOK, out)
}

func inspectionRuns(in engine.ResidentInspection) *localapi.InspectionRunPage {
	page := &localapi.InspectionRunPage{Items: []localapi.InspectionRun{}, HasMore: in.RunsNext > 0, NextBefore: in.RunsNext}
	for _, run := range in.Runs {
		item := localapi.InspectionRun{RunID: run.RunID, Status: run.Status, Reply: run.Reply, StartedAt: nsTime(run.StartedNS), FinishedAt: nsTime(run.FinishedNS),
			Inputs: []localapi.InspectionInput{}, Actions: []localapi.InspectionAction{}, ModelCalls: run.ModelCalls, ToolCalls: run.ToolCalls, FailedCalls: run.FailedCalls,
			ModelNS: run.ModelNS, ToolNS: run.ToolNS, Failure: run.Failure, Usage: runUsage(run.ModelEvents)}
		for _, input := range run.Inputs {
			item.Inputs = append(item.Inputs, inspectionInput(input))
		}
		if run.FinalMessageID != 0 {
			item.Final = &localapi.InspectionFinal{MessageID: run.FinalMessageID, Empty: run.FinalEmpty, TargetMessageID: run.FinalTargetID, Audience: run.FinalAudience}
		}
		for _, action := range run.Actions {
			item.Actions = append(item.Actions, inspectionAction(action))
		}
		page.Items = append(page.Items, item)
	}
	return page
}

func inspectionFolds(in engine.ResidentInspection) *localapi.InspectionFoldPage {
	page := &localapi.InspectionFoldPage{Items: []localapi.InspectionFold{}, HasMore: in.FoldsNext > 0, NextBefore: in.FoldsNext}
	for _, f := range in.Folds {
		page.Items = append(page.Items, localapi.InspectionFold{ID: f.ID, Level: f.Level, From: localapi.InspectionPoint{MessageID: f.FromID, At: nsTime(f.FromNS)},
			Through: localapi.InspectionPoint{MessageID: f.ThroughID, At: nsTime(f.ThroughNS)}, TextBytes: f.TextBytes, Model: f.Model, CreatedAt: nsTime(f.CreatedNS), Accepted: in.Accepted[f.ID]})
	}
	return page
}

func inspectionInput(in store.InspectionInput) localapi.InspectionInput {
	return localapi.InspectionInput{MessageID: in.MessageID, At: nsTime(in.CreatedNS), Kind: in.Kind, Via: in.Via, Event: in.Event, JobKind: in.JobKind, Audience: in.Audience, Outcome: in.Outcome}
}

func inspectionAction(a store.ResidentAction) localapi.InspectionAction {
	return localapi.InspectionAction{Kind: a.Kind, Audience: a.Audience, TargetMessageID: a.TargetMessageID, At: nsTime(a.CreatedNS)}
}
