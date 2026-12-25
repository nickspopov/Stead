package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func execSQLite(t *testing.T, dbPath, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite for trigger: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(stmt); err != nil {
		t.Fatalf("exec sqlite %q: %v", stmt, err)
	}
}

func TestRunGoldenExtra(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(t *testing.T) string
	}{
		// --- Group 1: Uncovered Loop Paths ---
		{"loop_try_respond_closed_engine", scenarioLoopTryRespondClosedEngine},
		{"loop_await_gate_cancelled", scenarioLoopAwaitGateCancelled},
		{"loop_stale_epoch_ordinary", scenarioLoopStaleEpochOrdinary},
		{"loop_stale_epoch_resident_stopping", scenarioLoopStaleEpochResidentStopping},
		{"loop_resident_no_context_manager", scenarioLoopResidentNoContextManager},
		{"loop_err_resume_obsolete", scenarioLoopErrResumeObsolete},
		{"loop_resident_not_on_during_start_no_epoch", scenarioLoopResidentNotOnDuringStartNoEpoch},
		{"loop_resident_not_on_during_start_with_epoch", scenarioLoopResidentNotOnDuringStartWithEpoch},
		{"loop_model_wait_callback", scenarioLoopModelWaitCallback},
		{"loop_memory_rebuild_never_settles", scenarioLoopMemoryRebuildNeverSettles},
		{"loop_native_rows_with_tool_calls", scenarioLoopNativeRowsWithToolCalls},
		{"loop_native_steering_between_step_and_native_check", scenarioLoopNativeSteeringBetweenStepAndNativeCheck},
		{"loop_native_steering_next_error", scenarioLoopNativeSteeringNextError},
		{"loop_goal_cue_not_stored_no_steer", scenarioLoopGoalCueNotStoredNoSteer},
		{"loop_goal_cue_not_stored_next_steers", scenarioLoopGoalCueNotStoredNextSteers},
		{"loop_goal_cue_not_stored_next_error", scenarioLoopGoalCueNotStoredNextError},
		{"loop_next_steers_after_goal_done", scenarioLoopNextSteersAfterGoalDone},
		{"loop_signal_method_from_cell", scenarioLoopSignalMethodFromCell},
		{"loop_invalid_tool_batch_args", scenarioLoopInvalidToolBatchArgs},

		// --- Group 2: Error Paths & SQLite Fault Injection ---
		{"err_sqlite_start_run_fail", scenarioErrSQLiteStartRunFail},
		{"err_sqlite_complete_run_fail", scenarioErrSQLiteCompleteRunFail},
		{"err_sqlite_complete_run_fail_resident", scenarioErrSQLiteCompleteRunFailResident},
		{"err_sqlite_finish_run_fail_in_defer", scenarioErrSQLiteFinishRunFailInDefer},
		{"err_sqlite_append_batch_fail", scenarioErrSQLiteAppendBatchFail},
		{"err_sqlite_append_goal_cue_fail", scenarioErrSQLiteAppendGoalCueFail},
		{"err_sqlite_run_events_fail", scenarioErrSQLiteRunEventsFail},
		{"err_sqlite_state_write_fail_goal", scenarioErrSQLiteStateWriteFailGoal},
		{"err_sqlite_summaries_fail_overflow", scenarioErrSQLiteSummariesFailOverflow},
		{"err_model_config_corrupt", scenarioErrModelConfigCorrupt},
		{"err_slack_thread_fail", scenarioErrSlackThreadFail},
		{"err_next_callback_step_top_fail", scenarioErrNextCallbackStepTopFail},
		{"err_next_callback_after_model_fail", scenarioErrNextCallbackAfterModelFail},
		{"err_pending_compaction_fail", scenarioErrPendingCompactionFail},
		{"err_overflow_compaction_fail", scenarioErrOverflowCompactionFail},
		{"err_provider_data_unprojectable", scenarioErrProviderDataUnprojectable},
		{"err_missing_media_history", scenarioErrMissingMediaHistory},
		{"err_owner_images_invalid", scenarioErrOwnerImagesInvalid},
		{"err_skills_discover_fail", scenarioErrSkillsDiscoverFail},
		{"err_memory_snapshot_fail_no_context", scenarioErrMemorySnapshotFailNoContext},
		{"err_memory_reconcile_fail_resident", scenarioErrMemoryReconcileFailResident},
		{"err_kernel_execute_crash", scenarioErrKernelExecuteCrash},
		{"err_checkpoint_store_fail", scenarioErrCheckpointStoreFail},

		// --- Group 3: Stop & Crash at Borders + Fresh Engine Recovery ---
		{"border_cancel_after_store_before_request", scenarioBorderCancelAfterStoreBeforeRequest},
		{"border_cancel_after_answer_before_complete", scenarioBorderCancelAfterAnswerBeforeComplete},
		{"border_cancel_between_two_cells", scenarioBorderCancelBetweenTwoCells},
	}

	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			t.Parallel()
			got := sc.run(t)
			assertGolden(t, sc.name, got)
		})
	}
}

// --- Group 1: Uncovered Loop Paths ---

func scenarioLoopTryRespondClosedEngine(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.e.Close(); err != nil {
		t.Fatal(err)
	}
	ans, started, err := env.e.TryRespondInput(ctx, id, "k-closed", "After close")
	env.rec.recordReturn("TryRespondInput", ans, started, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopAwaitGateCancelled(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s := env.e.get(id)
	s.gate <- struct{}{}
	defer func() { <-s.gate }()
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	ans, err := env.e.Respond(cancelCtx, id, "Cancelled waiting for gate")
	env.rec.recordReturn("Respond", ans, false, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopStaleEpochOrdinary(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(input.WithResidentEpoch(ctx, 1), id, "Epoch on ordinary conv")
	env.rec.recordReturn("Respond(staleEpochOrdinary)", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopStaleEpochResidentStopping(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, st := createGoldenResident(t, env, nil)
	if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(input.WithResidentEpoch(ctx, st.Epoch), id, "Epoch while stopping")
	env.rec.recordReturn("Respond(stoppingWithEpoch)", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopResidentNoContextManager(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{noContext: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, _ := createGoldenResident(t, env, nil)
	ans, err := env.e.Respond(ctx, id, "Resident without context manager")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopErrResumeObsolete(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true, withTasks: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	adm, err := env.e.Tasks.Enqueue(ctx, id, "resume-key-obsolete", "Obsolete resume", store.Source{Kind: "host", Event: eventGoalResume, ID: "stale-resume-id"})
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.respond(ctx, id, "Obsolete resume", nil, nil, "task:"+adm.ID)
	env.rec.recordReturn("respond(obsoleteResume)", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopResidentNotOnDuringStartNoEpoch(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	var epoch int64
	env = newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, st := createGoldenResident(t, env, nil)
	resID, epoch = id, st.Epoch
	env.e.SlackThread = func(c context.Context, _ string) (bool, error) {
		// Transition Resident to Stopping between line 299 and StartResidentRunMessage (line 356).
		if err := env.e.BeginResidentStop(c, resID, epoch); err != nil {
			t.Fatal(err)
		}
		return false, nil
	}
	ans, err := env.e.Respond(ctx, id, "Turns stopping before start")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopResidentNotOnDuringStartWithEpoch(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	var epoch int64
	env = newGoldenEnv(t, goldenOpts{withBoard: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, st := createGoldenResident(t, env, nil)
	resID, epoch = id, st.Epoch
	env.e.SlackThread = func(c context.Context, _ string) (bool, error) {
		if err := env.e.BeginResidentStop(c, resID, epoch); err != nil {
			t.Fatal(err)
		}
		return false, nil
	}
	ans, err := env.e.Respond(input.WithResidentEpoch(ctx, epoch), id, "Turns stopping before start with epoch")
	env.rec.recordReturn("Respond(withEpoch)", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopModelWaitCallback(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	env = newGoldenEnv(t, goldenOpts{}, func(callCtx context.Context, _ int, _ provider.Request) (provider.Result, error) {
		provider.ReportModelWait(callCtx, true)
		runID, _, _ := env.e.Store.LatestRun(callCtx, env.convID)
		env.rec.note(fmt.Sprintf("MODEL_DELAYED_DURING_WAIT=%v", env.e.ModelDelayed(runID)))
		provider.ReportModelWait(callCtx, false)
		env.rec.note(fmt.Sprintf("MODEL_DELAYED_AFTER_CLEAR=%v", env.e.ModelDelayed(runID)))
		return provider.Result{Text: "Answered after model wait."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	env.convID = id
	ans, err := env.e.Respond(ctx, id, "Slow model")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopMemoryRebuildNeverSettles(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	// On every summarize call during BuildStep, write a new memory commit and overwrite the
	// cursor base so reconcileBuiltMemory always requests a rebuild until maxResidentMemoryRebuilds is exhausted.
	env = newGoldenEnv(t, goldenOpts{
		realMemory: true,
		summarize: func(sCtx context.Context, prompt string) (string, error) {
			env.summarizeCalls++
			if resID != "" && env.summarizeCalls <= 5 {
				raw, _ := env.db.GetState(sCtx, contextmanager.MemoryCursorKey(resID))
				if len(raw) > 0 {
					var cur contextmanager.MemoryCursor
					if json.Unmarshal(raw, &cur) == nil {
						cur.Notes = fmt.Sprintf("drift-%d", env.summarizeCalls)
						updated, _ := json.Marshal(cur)
						_ = env.db.PutState(sCtx, contextmanager.MemoryCursorKey(resID), updated)
					}
				}
			}
			return fmt.Sprintf("SUMMARY#%d(len=%d)", env.summarizeCalls, len(prompt)), nil
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Reply.", Usage: &provider.Usage{Input: 100, Output: 10, TotalTokens: 110}}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.BudgetTokens = 10000
		s.TailTokens = 60
		s.SegmentTokens = 60
		s.FoldTokens = 30
		s.FoldTargetTokens = 30
	})
	resID = id
	// Seed enough messages so BuildStep invokes summarize on every rebuild attempt.
	for i := range 4 {
		if _, err := env.e.Store.AppendBatch(ctx, id, []store.Message{
			{Role: "user", Text: fmt.Sprintf("seed-%d %s", i, strings.Repeat("x", 500)), Source: store.Source{Kind: "owner"}},
			{Role: "assistant", Text: "ok", Source: assistantSource},
		}); err != nil {
			t.Fatal(err)
		}
	}
	ans, err := env.e.Respond(ctx, id, "Trigger unsettled rebuild")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopNativeRowsWithToolCalls(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		withKernel: true,
		cfgMutate: func(c *Config) {
			c.Provider = provider.ClaudeCLIProvider
			c.Model = "sonnet"
		},
	}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text:       "Native row + python cell together.",
				NativeRows: []provider.Message{{Role: "user", Text: "[host context] native tool note: {}"}},
				ToolCalls:  []provider.ToolCall{reviewCell("tc-nat-1", "2 + 3")},
			}, nil
		case 2:
			return provider.Result{Text: "Done both."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.e.SetNativeTool(ctx, id, "Artifact", true, nil); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Run native + tool")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopNativeSteeringBetweenStepAndNativeCheck(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	env = newGoldenEnv(t, goldenOpts{
		cfgMutate: func(c *Config) {
			c.Provider = provider.ClaudeCLIProvider
			c.Model = "sonnet"
		},
	}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				Text:       "Requesting native tool.",
				NativeRows: []provider.Message{{Role: "user", Text: "[host context] native tool requested: {}"}},
			}, nil
		case 2:
			return provider.Result{Text: "Read mid-build steer before allowing native tool."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	if err := env.e.SetNativeTool(ctx, id, "Artifact", true, nil); err != nil {
		t.Fatal(err)
	}
	nextCalls := 0
	next := func(c context.Context, run string, closing bool) (bool, error) {
		nextCalls++
		env.rec.note(fmt.Sprintf("NEXT_CALLBACK call=%d closing=%v", nextCalls, closing))
		// Call 1 = step 1 top (466); Call 2 = step 1 after model (758); Call 3 = step 2 top (466); Call 4 = step 2 nativeRequested check (624)!
		if nextCalls == 4 {
			msgID, err := env.e.Store.AppendRunMessage(c, run, "native-mid-steer", store.Message{Role: "user", Text: "Steered right before native allow", Source: store.Source{Kind: "owner"}})
			if err != nil {
				return false, err
			}
			env.e.observeMessages(convID, run, []store.Message{{ID: msgID, Role: "user"}})
			return true, nil
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Publish artifact", nil, nil, "nat-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopNativeSteeringNextError(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		cfgMutate: func(c *Config) {
			c.Provider = provider.ClaudeCLIProvider
			c.Model = "sonnet"
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			Text:       "Requesting native tool.",
			NativeRows: []provider.Message{{Role: "user", Text: "[host context] native tool requested: {}"}},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.e.SetNativeTool(ctx, id, "Artifact", true, nil); err != nil {
		t.Fatal(err)
	}
	nextCalls := 0
	next := func(_ context.Context, _ string, _ bool) (bool, error) {
		nextCalls++
		if nextCalls == 4 {
			return false, errors.New("injected next error at nativeRequested")
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Publish artifact", nil, nil, "nat-err-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopGoalCueNotStoredNoSteer(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID, goalID string
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Step 1 answer."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	g, err := env.e.createGoal(ctx, id, "Goal paused mid-step", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	goalID = g.ID
	calls := 0
	next := func(_ context.Context, _ string, closing bool) (bool, error) {
		calls++
		env.rec.note(fmt.Sprintf("NEXT call=%d closing=%v", calls, closing))
		// Call 2 is line 758 (after goalContinuation decided continueGoal=true, before appendGoalCue at line 798).
		if calls == 2 {
			if err := env.e.PauseOwnerGoal(ctx, convID, goalID, nil); err != nil {
				t.Fatal(err)
			}
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Go", nil, nil, "gc-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopGoalCueNotStoredNextSteers(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID, goalID string
	steeredOnce := false
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call == 1 {
			return provider.Result{Text: "Step 1 answer."}, nil
		}
		return provider.Result{Text: "Step 2 after next steer."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	g, err := env.e.createGoal(ctx, id, "Goal paused mid-step then steered", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	goalID = g.ID
	calls := 0
	next := func(c context.Context, run string, closing bool) (bool, error) {
		calls++
		env.rec.note(fmt.Sprintf("NEXT call=%d closing=%v", calls, closing))
		if calls == 2 {
			if err := env.e.PauseOwnerGoal(ctx, convID, goalID, nil); err != nil {
				t.Fatal(err)
			}
			return false, nil
		}
		if closing && !steeredOnce {
			steeredOnce = true
			msgID, err := env.e.Store.AppendRunMessage(c, run, "gc-steer-1", store.Message{Role: "user", Text: "Steer after goal paused", Source: store.Source{Kind: "owner"}})
			if err != nil {
				return false, err
			}
			env.e.observeMessages(convID, run, []store.Message{{ID: msgID, Role: "user"}})
			return true, nil
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Go", nil, nil, "gc-k2", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopGoalCueNotStoredNextError(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID, goalID string
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Step 1 answer."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	g, err := env.e.createGoal(ctx, id, "Goal paused then next fails", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	goalID = g.ID
	calls := 0
	next := func(_ context.Context, _ string, closing bool) (bool, error) {
		calls++
		if calls == 2 {
			if err := env.e.PauseOwnerGoal(ctx, convID, goalID, nil); err != nil {
				t.Fatal(err)
			}
			return false, nil
		}
		if closing {
			return false, errors.New("injected next error after goal cue not stored")
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Go", nil, nil, "gc-k3", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopNextSteersAfterGoalDone(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var convID string
	steeredOnce := false
	env = newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		if call == 1 {
			if _, err := env.e.completeGoal(ctx, convID, true); err != nil {
				t.Fatal(err)
			}
			return provider.Result{Text: "Goal achieved."}, nil
		}
		return provider.Result{Text: "Answered follow-up steer after goal done."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	convID = id
	if _, err := env.e.createGoal(ctx, id, "One-step goal", 0, true); err != nil {
		t.Fatal(err)
	}
	next := func(c context.Context, run string, closing bool) (bool, error) {
		env.rec.note(fmt.Sprintf("NEXT closing=%v", closing))
		if closing && !steeredOnce {
			steeredOnce = true
			msgID, err := env.e.Store.AppendRunMessage(c, run, "after-goal-steer", store.Message{Role: "user", Text: "One more thing after goal done", Source: store.Source{Kind: "owner"}})
			if err != nil {
				return false, err
			}
			env.e.observeMessages(convID, run, []store.Message{{ID: msgID, Role: "user"}})
			return true, nil
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Do goal", nil, nil, "gd-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopSignalMethodFromCell(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true, realMemory: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				ToolCalls: []provider.ToolCall{reviewCell("tc-sig-1", `stead.memory.list()`)},
			}, nil
		case 2:
			return provider.Result{Text: "Listed memory."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Call signal method")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioLoopInvalidToolBatchArgs(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{{ID: "tc-no-code", Name: "python_repl", Arguments: json.RawMessage(`{}`)}},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Missing code arg")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

// --- Group 2: Error Paths & SQLite Fault Injection ---

func scenarioErrSQLiteStartRunFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_runs_insert BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT, 'injected start run failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail on start run")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteCompleteRunFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answer that fails CompleteRun."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_complete_run BEFORE UPDATE ON runs WHEN NEW.status = 'completed' BEGIN SELECT RAISE(ABORT, 'injected complete run failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail CompleteRun")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteCompleteRunFailResident(t *testing.T) string {
	ctx := context.Background()
	var env *goldenEnv
	var resID string
	env = newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		for i := range 6 {
			if _, err := env.e.Store.AppendBatch(ctx, resID, []store.Message{
				{Role: "user", Text: fmt.Sprintf("prep-seed-%d %s", i, strings.Repeat("q", 2000)), Source: store.Source{Kind: "owner"}},
				{Role: "assistant", Text: "noted", Source: assistantSource},
			}); err != nil {
				t.Fatal(err)
			}
		}
		return provider.Result{
			Text:  "Resident answer whose CompleteRun fails.",
			Usage: &provider.Usage{Input: 180, Output: 30, TotalTokens: 210},
		}, nil
	})
	id, _ := createGoldenResident(t, env, func(s *store.ResidentSettings) {
		s.AutoReply = true
		s.BudgetTokens = 10000
		s.TailTokens = 60
		s.SegmentTokens = 60
		s.FoldTokens = 30
		s.FoldTargetTokens = 30
	})
	resID = id
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_res_complete BEFORE UPDATE ON runs WHEN NEW.status = 'completed' BEGIN SELECT RAISE(ABORT, 'injected resident complete run failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail CompleteRun on Resident")
	waitPrepIdle(t, env.e, id)
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteFinishRunFailInDefer(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{}, errors.New("provider failed")
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_runs_update BEFORE UPDATE ON runs BEGIN SELECT RAISE(ABORT, 'injected finish run failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail both provider and FailRun")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteAppendBatchFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("tc-1", "1+1")}}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_assistant_msg BEFORE INSERT ON messages WHEN NEW.role = 'assistant' BEGIN SELECT RAISE(ABORT, 'injected batch append failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail AppendBatchStates")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteAppendGoalCueFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Step 1 working."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Goal whose cue fails to append", 0, true); err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_goal_cue BEFORE INSERT ON messages WHEN NEW.role = 'assistant' BEGIN SELECT RAISE(ABORT, 'injected goal cue failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteRunEventsFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answer with broken run_events."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_run_events BEFORE INSERT ON run_events BEGIN SELECT RAISE(ABORT, 'injected run_events failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Fail run_events")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteStateWriteFailGoal(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withHarness: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.e.createGoal(ctx, id, "Goal whose turn count fails", 0, true); err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_goal_state BEFORE UPDATE ON state WHEN NEW.key LIKE 'continual/%' BEGIN SELECT RAISE(ABORT, 'injected goal state failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Go")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSQLiteSummariesFailOverflow(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{}, provider.ErrRequestTooLarge
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = env.e.Store.AppendBatch(ctx, id, []store.Message{
		{Role: "user", Text: strings.Repeat("old user ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant ", 20), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("old user 2 ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant 2 ", 20), Source: assistantSource},
	})
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_summaries BEFORE INSERT ON summaries BEGIN SELECT RAISE(ABORT, 'injected summary failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Overflow with failing summaries table")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrModelConfigCorrupt(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, fmt.Sprintf(`INSERT INTO state(key, value) VALUES('conversation-model/%s', '{corrupt json')`, id))
	ans, err := env.e.Respond(ctx, id, "Corrupt model config")
	env.rec.recordReturn("Respond", ans, false, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSlackThreadFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	env.e.SlackThread = func(_ context.Context, _ string) (bool, error) {
		return false, errors.New("injected slack thread lookup error")
	}
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Slack lookup fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrNextCallbackStepTopFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := func(_ context.Context, _ string, _ bool) (bool, error) {
		return false, errors.New("injected next error at step top")
	}
	ans, err := env.e.respondSteered(ctx, id, "Fail at step top next", nil, nil, "nt-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrNextCallbackAfterModelFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "Answer before next error."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	next := func(_ context.Context, _ string, closing bool) (bool, error) {
		if closing {
			return false, errors.New("injected next error after model")
		}
		return false, nil
	}
	ans, err := env.e.respondSteered(ctx, id, "Fail at closing next", nil, nil, "nc-k1", next)
	env.rec.recordReturn("respondSteered", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrPendingCompactionFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		summarize: func(_ context.Context, _ string) (string, error) {
			return "", errors.New("injected summarizer failure")
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = env.e.Store.AppendBatch(ctx, id, []store.Message{
		{Role: "user", Text: "Earlier q1", Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: "Earlier a1", Source: assistantSource},
		{Role: "user", Text: "Earlier q2", Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: "Earlier a2", Source: assistantSource},
	})
	if _, err := env.e.RequestCompaction(ctx, id, "focus"); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Pending compaction fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrOverflowCompactionFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		summarize: func(_ context.Context, _ string) (string, error) {
			return "", errors.New("injected overflow summarizer failure")
		},
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{}, provider.ErrRequestTooLarge
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = env.e.Store.AppendBatch(ctx, id, []store.Message{
		{Role: "user", Text: strings.Repeat("old user ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant ", 20), Source: assistantSource},
		{Role: "user", Text: strings.Repeat("old user 2 ", 20), Source: store.Source{Kind: "owner"}},
		{Role: "assistant", Text: strings.Repeat("old assistant 2 ", 20), Source: assistantSource},
	})
	ans, err := env.e.Respond(ctx, id, "Overflow compaction fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrProviderDataUnprojectable(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a history row with invalid ProviderData JSON directly via SQLite.
	execSQLite(t, env.dbPath, fmt.Sprintf(`INSERT INTO messages(conversation_id, role, text, tool_call_id, tool_name, arguments, provider_data, source) VALUES('%s', 'assistant', 'bad', '', '', '', '{invalid json', '{"kind":"assistant"}')`, id))
	ans, err := env.e.Respond(ctx, id, "Unprojectable provider data")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrMissingMediaHistory(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, fmt.Sprintf(`INSERT INTO messages(conversation_id, role, text, tool_call_id, tool_name, arguments, images, source) VALUES('%s', 'user', 'bad img', '', '', '', '{invalid images json', '{"kind":"owner"}')`, id))
	ans, err := env.e.Respond(ctx, id, "Invalid history media")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrOwnerImagesInvalid(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.respond(ctx, id, "Invalid owner image", json.RawMessage(`{not-an-array`), nil, "")
	env.rec.recordReturn("respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrSkillsDiscoverFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withSkills: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	// Create a dangling / broken skills directory (replace skills dir with a regular file so Discover fails).
	// Create a broken skill entry (unreadable SKILL.md) inside the agent skills dir so Discover returns an error.
	badSkill := filepath.Join(env.dir, "agent", "skills", "broken-skill")
	if err := os.MkdirAll(badSkill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(badSkill, "SKILL.md"), 0o700); err != nil {
		t.Fatal(err)
	}
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Discover skills fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrMemorySnapshotFailNoContext(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{noContext: true, realMemory: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	// Corrupt the git memory repo by removing .git so Memory.Snapshot fails.
	if err := os.RemoveAll(filepath.Join(env.dir, "memory", ".git")); err != nil {
		t.Fatal(err)
	}
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Memory snapshot fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrMemoryReconcileFailResident(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{realMemory: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "nope"}, nil
	})
	id, _ := createGoldenResident(t, env, nil)
	if err := os.RemoveAll(filepath.Join(env.dir, "memory", ".git")); err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Resident memory reconcile fails")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrKernelExecuteCrash(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{reviewCell("tc-crash", "import os\nos._exit(1)")},
		}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Crash kernel mid-cell")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioErrCheckpointStoreFail(t *testing.T) string {
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, call int, _ provider.Request) (provider.Result, error) {
		switch call {
		case 1:
			return provider.Result{
				ToolCalls: []provider.ToolCall{reviewCell("tc-ckpt", "x = 123\nstead.call('kernel.checkpoint')")},
			}, nil
		case 2:
			return provider.Result{Text: "Checkpoint failed as expected."}, nil
		default:
			return provider.Result{}, fmt.Errorf("unexpected call %d", call)
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	execSQLite(t, env.dbPath, `CREATE TRIGGER fail_checkpoint BEFORE INSERT ON state WHEN NEW.key LIKE 'kernel-checkpoint/%' BEGIN SELECT RAISE(ABORT, 'injected checkpoint store failure'); END;`)
	ans, err := env.e.Respond(ctx, id, "Checkpoint with failing state table")
	env.rec.recordReturn("Respond", ans, true, err)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

// --- Group 3: Stop & Crash at Borders + Fresh Engine Recovery ---

func reopenAndRecover(t *testing.T, env *goldenEnv, id string) {
	t.Helper()
	ctx := context.Background()
	db2, err := store.Open(env.dbPath)
	if err != nil {
		t.Fatalf("reopen store: %v", err)
	}
	defer func() { _ = db2.Close() }()
	recovered, err := db2.RecoverInterrupted(ctx)
	if err != nil {
		t.Fatalf("RecoverInterrupted: %v", err)
	}
	e2 := &Engine{Store: db2, Config: env.e.Config}
	defer func() { _ = e2.Close() }()
	reconcileErr := e2.reconcileTools(ctx, id)
	env.rec.note(fmt.Sprintf("=== FRESH_ENGINE_RECOVERY ===\nrecovered_runs=%d reconcile_tools_err=%q", recovered, fmt.Sprint(reconcileErr)))
}

func scenarioBorderCancelAfterStoreBeforeRequest(t *testing.T) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "should not be called"}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Cancel ctx on EventRunStarted (after StartRunMessage, before step 1 ctx.Err() check at line 454).
	origObs := env.e.Observer
	env.e.Observer = observerFunc(func(ev Event) {
		origObs.Observe(ev)
		if ev.Kind == EventRunStarted {
			cancel()
		}
	})
	ans, err := env.e.Respond(ctx, id, "Cancel after store row")
	env.rec.recordReturn("Respond", ans, true, err)
	reopenAndRecover(t, env, id)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioBorderCancelAfterAnswerBeforeComplete(t *testing.T) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env := newGoldenEnv(t, goldenOpts{}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		// Cancel ctx just as the model finishes returning the final answer, before CompleteRun.
		cancel()
		return provider.Result{Text: "Answer right before cancel."}, nil
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Cancel after answer before CompleteRun")
	env.rec.recordReturn("Respond", ans, true, err)
	reopenAndRecover(t, env, id)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}

func scenarioBorderCancelBetweenTwoCells(t *testing.T) string {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var env *goldenEnv
	env = newGoldenEnv(t, goldenOpts{withKernel: true}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{
			ToolCalls: []provider.ToolCall{
				reviewCell("tc-b1", "10 + 1"),
				reviewCell("tc-b2", "import time\ntime.sleep(5)"),
			},
		}, nil
	})
	// Wrap Observer so we cancel ctx the instant cell 1 finishes (before cell 2 runs).
	origObs := env.e.Observer
	env.e.Observer = observerFunc(func(ev Event) {
		origObs.Observe(ev)
		if ev.Kind == EventToolFinished && ev.ToolCallID == "tc-b1" {
			cancel()
		}
	})
	id, err := env.e.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ans, err := env.e.Respond(ctx, id, "Cancel between two cells")
	env.rec.recordReturn("Respond", ans, true, err)
	reopenAndRecover(t, env, id)
	env.rec.recordDB(t, env.dbPath)
	return env.rec.String()
}
