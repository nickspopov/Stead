package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

func (t *turn) runTools(st *stepState) error {
	t.textContinuations = 0
	var batch []store.Message
	if len(st.result.ToolCalls) > 0 || st.assistant.Text != "" {
		batch = append(batch, st.assistant)
	}
	nativeRows := make([]store.Message, len(st.result.NativeRows))
	for i, m := range st.result.NativeRows {
		nativeRows[i] = nativeToolRow(m, t.run)
	}
	if t.nativeRequested = len(nativeRows) > 0 && len(st.result.ToolCalls) == 0; t.nativeRequested {
		batch = append(batch, nativeRows...)
	} else {
		batch = append(nativeRows, batch...) // a call and its result stay together
	}
	seen := map[string]bool{}
	for _, call := range st.result.ToolCalls {
		if seen[call.ID] {
			return errors.New("duplicate tool call ID")
		}
		seen[call.ID] = true
		if call.ID == "" || call.Name != "python_repl" {
			return errors.New("invalid tool batch")
		}
		var args struct {
			Code *string `json:"code"`
		}
		if json.Unmarshal(call.Arguments, &args) != nil || args.Code == nil {
			return errors.New("invalid tool batch arguments")
		}
		batch = append(batch, store.Message{Role: "assistant", ToolCallID: call.ID, ToolName: call.Name, Arguments: string(call.Arguments), Source: assistantSource, RunID: t.run})
	}
	ids, err := t.e.Store.AppendBatchStates(t.ctx, t.id, batch, st.notice.Accept)
	if err != nil {
		return err
	}
	t.overflowErr = nil
	t.e.observeMessages(t.id, t.run, withIDs(batch, ids))
	// A cell can run for hours: it must not hold the step, whose request has the
	// whole context.
	calls, pin, seenGoal, skillSnapshot := st.result.ToolCalls, st.pin, st.seenGoal, st.skillSnapshot
	for i, call := range calls {
		if err := t.runToolCell(pin, seenGoal, skillSnapshot, call, calls[i:]); err != nil {
			return err
		}
	}
	return nil
}

func (t *turn) runToolCell(pin *memoryPin, seenGoal *goalSeen, skillSnapshot skills.Catalog, call provider.ToolCall, remaining []provider.ToolCall) error {
	if call.Name != "python_repl" || call.ID == "" {
		return errors.New("invalid model tool call")
	}
	var args struct {
		Code *string `json:"code"`
	}
	if json.Unmarshal(call.Arguments, &args) != nil || args.Code == nil {
		return errors.New("invalid Python tool arguments")
	}
	t.toolStarted, t.toolDetail = time.Now(), call.Name
	t.e.observe(Event{Kind: EventToolStarted, ConversationID: t.id, RunID: t.run, ToolCallID: call.ID, ToolName: call.Name})
	if t.s.kernel == nil {
		t.toolDetail += " kernel-start"
	}
	if err := t.e.ensureKernel(t.ctx, t.id, t.s, t.config); err != nil {
		t.failure = store.FailureKernelStart
		if t.ctx.Err() == nil {
			err = errors.Join(err, t.e.recordKernelUnavailable(t.ctx, t.id, t.run, remaining, err))
		}
		return err
	}

	var skillReport *kernel.SkillRefresh
	if t.e.Skills != nil {
		report, refreshErr := t.s.kernel.RefreshSkills(t.ctx, skillSnapshot.PythonModules())
		if refreshErr != nil {
			t.failure = store.FailureExecute
			return refreshErr
		}
		skillReport = &report
		if report.RestartRequired {
			skipped, _ := json.Marshal(map[string]any{"error": "Configured skill source changed. This Python cell was NOT executed. Namespace retained; request an explicit owner restart (unsupported state may be lost), or revert the source.", "skills": report})
			ids, err := t.e.Store.AppendBatch(t.ctx, t.id, []store.Message{{Role: "tool", Text: string(skipped), ToolCallID: call.ID, ToolName: call.Name, Source: toolSource, RunID: t.run}})
			if err != nil {
				return err
			}
			t.e.observeToolResult(t.id, t.run, ids[0], call.ID, call.Name, "error", t.toolStarted)
			t.e.recordRunEvent(t.ctx, t.run, t.id, "tool", t.toolDetail, t.toolStarted, "error")
			t.toolStarted = time.Time{}
			return nil
		}
	}
	capturedImages := t.e.newCellImages(t.config)
	cellStarted := t.toolStarted
	e, ctx, id, run := t.e, t.ctx, t.id, t.run
	callID := call.ID
	t.s.kernel.SetHandler(func(callCtx context.Context, method string, arguments json.RawMessage) (json.RawMessage, error) {
		callCtx = context.WithValue(callCtx, memoryPinKey{}, pin)
		callCtx = carryProjectInstructions(callCtx, ctx)
		callCtx = carryOwnerInstructions(callCtx, ctx)
		callCtx = context.WithValue(callCtx, goalSeenKey{}, seenGoal)
		callCtx = context.WithValue(callCtx, artifactCellKey{}, artifactCell{toolCallID: callID, runID: run})
		result, err := e.capability(context.WithValue(callCtx, cellImagesKey{}, capturedImages), id, method, arguments)
		if slices.Contains(reflectionSignalMethods, method) {
			e.recordMemorySignal(callCtx, run, id, cellStarted, method, result, err)
		}
		return result, err
	})
	output, executeErr := t.s.kernel.Execute(t.ctx, *args.Code)
	if executeErr != nil {
		t.failure = store.FailureExecute
		_ = t.e.closeKernel(t.s)
		return fmt.Errorf("Python execution interrupted; effects may have occurred: %w", executeErr)
	}
	if skillReport != nil && len(skillReport.Warnings) == 0 && !skillReport.RestartRequired && skillReport.Stdout == "" && skillReport.Stderr == "" && skillReport.Error == "" {
		skillReport = nil
	}
	notice := takeRestoreNotice(t.s, skillSnapshot)
	images, imageErr := capturedImages.snapshot()
	if imageErr != nil {
		return imageErr
	}
	audio, media := capturedImages.taken()
	var toolResult any = output
	if skillReport != nil || notice != "" || media != nil {
		toolResult = struct {
			kernel.Result
			Skills     *kernel.SkillRefresh `json:"skills,omitempty"`
			HostNotice string               `json:"host_notice,omitempty"`
			Media      any                  `json:"media,omitempty"`
		}{output, skillReport, notice, media}
	}
	data, marshalErr := json.Marshal(toolResult)
	if marshalErr != nil {
		return marshalErr
	}
	resultIDs, err := t.e.Store.AppendBatch(t.ctx, t.id, []store.Message{{Role: "tool", Text: string(data), ToolCallID: call.ID, ToolName: call.Name, Images: images, Audio: audio, Source: toolSource, RunID: t.run}})
	if err != nil {
		return err
	}
	checkpoint, saveErr := t.s.kernel.Save(t.ctx)
	if saveErr != nil {
		t.toolDetail += " checkpoint-save"
		t.failure = store.FailureCheckpointSave
		return saveErr
	}
	checkpointData, saveErr := kernel.EncodeCheckpoint(checkpoint)
	if saveErr != nil {
		t.toolDetail += " checkpoint-encode"
		t.failure = store.FailureCheckpointEncode
		return saveErr
	}
	if saveErr = t.e.Store.PutState(t.ctx, "kernel/"+t.id, checkpointData); saveErr != nil {
		t.toolDetail += " checkpoint-store"
		t.failure = store.FailureCheckpointStore
		return saveErr
	}
	toolStatus := "ok"
	if output.Error != "" {
		toolStatus = "error"
	}
	t.e.observeToolResult(t.id, t.run, resultIDs[0], call.ID, call.Name, toolStatus, t.toolStarted)
	t.e.recordRunEvent(t.ctx, t.run, t.id, "tool", t.toolDetail, t.toolStarted, toolStatus)
	t.toolStarted = time.Time{}
	return nil
}
