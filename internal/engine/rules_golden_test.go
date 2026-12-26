package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

type rulesRow struct {
	name string
}

type rulesCase struct {
	env    *goldenEnv
	id     string
	rootID string
	goalID string
	jobID  string
	epoch  int64
}

func setupRulesRow(t *testing.T, row string, withAgreement, withMemory bool) *rulesCase {
	t.Helper()
	ctx := context.Background()
	env := newGoldenEnv(t, goldenOpts{
		withTasks:   true,
		withHarness: true,
		withBoard:   true,
		realMemory:  withMemory,
	}, func(_ context.Context, _ int, _ provider.Request) (provider.Result, error) {
		return provider.Result{Text: "ok"}, nil
	})
	env.e.ResolveModel = func(_ context.Context, sel string) (string, string, error) {
		p, m, _ := strings.Cut(sel, "/")
		return p, m, nil
	}
	env.e.ValidateModel = func(context.Context, string, string, string) error { return nil }
	env.e.Slack = func(_ context.Context, conv, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method == "slack.reply" && !strings.HasPrefix(conv, "slack-") {
			return json.RawMessage(`{"queued":true}`), nil
		}
		return json.RawMessage(`{"queued":true}`), nil
	}
	if err := env.e.ConfigureSessions(); err != nil {
		t.Fatal(err)
	}

	rc := &rulesCase{env: env}

	switch row {
	case "ordinary_root":
		id, err := env.e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		rc.id = id
		rc.rootID = id
		if withAgreement {
			// Also create an active Resident with Agreement attached so agreementGuard is active.
			createGoldenResident(t, env, func(s *store.ResidentSettings) { s.Agreement = true })
		}

	case "child":
		parent, err := env.e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		child, err := env.e.Tasks.Spawn(ctx, parent, "sub", "brief")
		if err != nil {
			t.Fatal(err)
		}
		rc.id = child.ID
		rc.rootID = parent
		if withAgreement {
			createGoldenResident(t, env, func(s *store.ResidentSettings) { s.Agreement = true })
		}

	case "slack_root":
		id, err := env.e.StartConversation(ctx)
		if err != nil {
			t.Fatal(err)
		}
		env.e.Slack = func(_ context.Context, _ string, _ string, _ json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"queued":true}`), nil
		}
		env.e.SlackThread = func(_ context.Context, conv string) (bool, error) {
			return conv == id, nil
		}
		rc.id = id
		rc.rootID = id
		if withAgreement {
			createGoldenResident(t, env, func(s *store.ResidentSettings) { s.Agreement = true })
		}

	case "resident_on":
		id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
			s.AutoReply = true
			s.Agreement = withAgreement
		})
		rc.id = id
		rc.rootID = id
		rc.epoch = st.Epoch

	case "resident_stopping":
		id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
			s.AutoReply = true
			s.Agreement = withAgreement
		})
		if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
			t.Fatal(err)
		}
		rc.id = id
		rc.rootID = id
		rc.epoch = st.Epoch

	case "resident_off":
		id, st := createGoldenResident(t, env, func(s *store.ResidentSettings) {
			s.AutoReply = true
			s.Agreement = withAgreement
		})
		if err := env.e.BeginResidentStop(ctx, id, st.Epoch); err != nil {
			t.Fatal(err)
		}
		if err := env.e.FinishResidentStop(ctx, id, st.Epoch); err != nil {
			t.Fatal(err)
		}
		rc.id = id
		rc.rootID = id
		rc.epoch = st.Epoch

	default:
		t.Fatalf("unknown row %q", row)
	}

	return rc
}

func fmtOutcome(norm *goldenNormalizer, err error) string {
	if err == nil {
		return "ok"
	}
	return "ERR: " + norm.norm(err.Error())
}

func TestRulesGolden(t *testing.T) {
	rows := []string{
		"ordinary_root",
		"child",
		"slack_root",
		"resident_on",
		"resident_stopping",
		"resident_off",
	}

	type colSpec struct {
		name          string
		withAgreement bool
		withMemory    bool
		run           func(t *testing.T, rc *rulesCase) string
	}

	cols := []colSpec{
		{
			name: "admission",
			run: func(_ *testing.T, rc *rulesCase) string {
				return fmtOutcome(rc.env.norm, rc.env.e.RequireSessionAdmission(context.Background(), rc.id))
			},
		},
		{
			name: "respond",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.Respond(context.Background(), rc.id, "ping")
				if err == nil {
					waitPrepIdle(t, rc.env.e, rc.id)
				}
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "input_stale_epoch",
			run: func(_ *testing.T, rc *rulesCase) string {
				staleCtx := input.WithResidentEpoch(context.Background(), 999)
				_, err := rc.env.e.Respond(staleCtx, rc.id, "stale")
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "tasks_fence",
			run: func(_ *testing.T, rc *rulesCase) string {
				ep, err := rc.env.e.ResidentEpochAt(context.Background(), rc.id, 0)
				if err != nil {
					return fmtOutcome(rc.env.norm, err)
				}
				return fmt.Sprintf("ok (epoch=%d)", ep)
			},
		},
		{
			name: "stop_cancel",
			run: func(_ *testing.T, rc *rulesCase) string {
				return fmtOutcome(rc.env.norm, rc.env.e.Cancel(rc.id))
			},
		},
		{
			name: "stop_host_admit",
			run: func(_ *testing.T, rc *rulesCase) string {
				unlock, err := rc.env.e.AdmitHostStop(context.Background(), rc.id)
				if err == nil {
					unlock()
				}
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "stop_conversation",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, _, err := rc.env.e.StopConversation(context.Background(), rc.id, "")
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "stop_subtree",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, _, _, err := rc.env.e.StopSubtree(context.Background(), rc.id)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "compaction_request",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.RequestCompaction(context.Background(), rc.id, "")
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "compaction_pending",
			run: func(_ *testing.T, rc *rulesCase) string {
				ctx := context.Background()
				if err := rc.env.e.saveCompactionStatus(ctx, rc.id, CompactionStatus{Pending: true, Status: "pending", Generation: 1}); err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				err := rc.env.e.CompactPending(ctx, rc.id)
				after, _ := rc.env.e.CompactionStatus(ctx, rc.id)
				return fmt.Sprintf("%s (pending=%v)", fmtOutcome(rc.env.norm, err), after.Pending)
			},
		},
		{
			name:       "reflection_auto",
			withMemory: true,
			run: func(_ *testing.T, rc *rulesCase) string {
				ctx := context.Background()
				// Enable step-count=1 reflection, establish the cursor on first message, then add a turn so non-Resident rows start reflection.
				settings := ReflectionSettings{Trigger: "step-count", StepCount: 1, Thinking: "low"}
				raw, _ := json.Marshal(settings)
				_ = rc.env.db.PutState(ctx, reflectionSettingsKey, raw)
				// Establish cursor at message 0, then record one real completed run so non-Resident rows start reflection.
				if err := rc.env.e.reflectAtTurnEnd(ctx, rc.id); err != nil {
					return fmtOutcome(rc.env.norm, err)
				}
				runID, _, err := rc.env.db.StartRunMessage(ctx, rc.id, store.Message{Role: "user", Text: "turn 1", Source: store.Source{Kind: "owner"}}, "")
				if err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				if _, err := rc.env.db.CompleteRun(ctx, runID, store.Message{Role: "assistant", Text: "answer 1", Source: assistantSource, RunID: runID}, false, nil); err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				if err := rc.env.e.reflectAtTurnEnd(ctx, rc.id); err != nil {
					return fmtOutcome(rc.env.norm, err)
				}
				run, active, _ := rc.env.e.activeReflection(ctx)
				if active && run.Conversation == rc.id {
					return "ok (started)"
				}
				return "ok (skipped)"
			},
		},
		{
			name:       "reflection_manual",
			withMemory: true,
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.reflectionRunCall(context.Background(), rc.id, json.RawMessage(`{}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "jobs_create_heartbeat_dest",
			run: func(_ *testing.T, rc *rulesCase) string {
				args := json.RawMessage(`{"name":"hb","prompt":"check","kind":"heartbeat","interval_seconds":60,"destination":"C123"}`)
				_, err := rc.env.e.taskCapability(context.Background(), rc.id, "jobs.schedule", args)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "jobs_create_heartbeat_nodest",
			run: func(_ *testing.T, rc *rulesCase) string {
				args := json.RawMessage(`{"name":"hb","prompt":"check","kind":"heartbeat","interval_seconds":60}`)
				raw, err := rc.env.e.taskCapability(context.Background(), rc.id, "jobs.schedule", args)
				if err != nil {
					return fmtOutcome(rc.env.norm, err)
				}
				var job tasks.Job
				_ = json.Unmarshal(raw, &job)
				dest := "none"
				if job.Destination != "" {
					dest = "self"
				}
				return fmt.Sprintf("ok (missed=%s dest=%s)", job.MissedPolicy, dest)
			},
		},
		{
			name: "jobs_update_dest_to_hb",
			run: func(_ *testing.T, rc *rulesCase) string {
				ctx := context.Background()
				job, err := rc.env.e.Tasks.Schedule(ctx, tasks.JobSpec{
					Name:           "existing",
					Prompt:         "work",
					ConversationID: rc.id,
					Destination:    "C123",
					Timezone:       "UTC",
					Interval:       time.Minute,
					Kind:           "interval",
					MissedPolicy:   "run_once",
					OverlapPolicy:  "skip",
					DSTPolicy:      "cron_standard",
				})
				if err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				args, _ := json.Marshal(map[string]any{
					"job_id":           job.ID,
					"name":             "existing",
					"prompt":           "work",
					"kind":             "heartbeat",
					"interval_seconds": 60,
				})
				_, err = rc.env.e.taskCapability(ctx, rc.id, "jobs.update", args)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name:          "agreement_edit",
			withAgreement: true,
			withMemory:    true,
			run: func(_ *testing.T, rc *rulesCase) string {
				return fmtOutcome(rc.env.norm, rc.env.e.agreementGuard(context.Background(), rc.id, "memory.write", "AGREEMENT.md"))
			},
		},
		{
			name: "sessions_list",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.sessionCapability(context.Background(), rc.id, "sessions.list", json.RawMessage(`{}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "sessions_peers",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.ListRootSessionPeers(context.Background(), rc.id)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "goal_set",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.createGoal(context.Background(), rc.id, "test goal", 0, true)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "goal_resume",
			run: func(_ *testing.T, rc *rulesCase) string {
				ctx := context.Background()
				g, err := rc.env.e.createGoal(ctx, rc.id, "pause then resume", 0, true)
				if err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				if err := rc.env.e.putGoalRuntime(ctx, rc.id, g, goalRuntime{Suspended: suspendedByOwner}, nil); err != nil {
					return "SETUP_ERR: " + rc.env.norm.norm(err.Error())
				}
				err = rc.env.e.ResumeOwnerGoal(ctx, rc.id, g.ID, nil)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "kernel_close",
			run: func(_ *testing.T, rc *rulesCase) string {
				return fmtOutcome(rc.env.norm, rc.env.e.closeSessionKernel(context.Background(), rc.id))
			},
		},
		{
			name: "kernel_checkpoint",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.capability(context.Background(), rc.id, "kernel.checkpoint", json.RawMessage(`{}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "context_inspect",
			run: func(_ *testing.T, rc *rulesCase) string {
				insp, err := rc.env.e.ContextInspection(context.Background(), rc.id)
				if err != nil {
					return fmtOutcome(rc.env.norm, err)
				}
				return fmt.Sprintf("ok (prompt_version=%q)", insp.Current.PromptVersion)
			},
		},
		{
			name: "model_change",
			run: func(_ *testing.T, rc *rulesCase) string {
				return fmtOutcome(rc.env.norm, rc.env.e.SetConversationModel(context.Background(), rc.id, "test", "test-model-2", "low"))
			},
		},
		{
			name: "slack_reply",
			run: func(_ *testing.T, rc *rulesCase) string {
				cellCtx := context.WithValue(context.Background(), artifactCellKey{}, artifactCell{runID: "r1", toolCallID: "tc1"})
				_, err := rc.env.e.capability(cellCtx, rc.id, "slack.reply", json.RawMessage(`{"text":"hi"}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "reminder_create",
			run: func(_ *testing.T, rc *rulesCase) string {
				at := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
				args, _ := json.Marshal(map[string]string{"text": "ping", "at": at})
				_, err := rc.env.e.reminderCapability(context.Background(), rc.id, "reminders.create", args)
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "process_notice",
			run: func(_ *testing.T, rc *rulesCase) string {
				// Hold the conversation gate so admitted rows return the deferred error while fenced rows drop with nil.
				s := rc.env.e.get(rc.id)
				s.gate <- struct{}{}
				defer func() { <-s.gate }()
				err := rc.env.e.NotifyProcess(context.Background(), processes.Event{OwnerID: rc.id, ID: "proc-1"})
				if err == nil {
					return "ok (fenced/dropped)"
				}
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "resident_settings",
			run: func(_ *testing.T, rc *rulesCase) string {
				_, err := rc.env.e.capability(context.Background(), rc.id, "resident.settings", json.RawMessage(`{}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
		{
			name: "resident_turn_off",
			run: func(_ *testing.T, rc *rulesCase) string {
				cellCtx := context.WithValue(context.Background(), artifactCellKey{}, artifactCell{runID: "r1", toolCallID: "tc1"})
				_, err := rc.env.e.capability(cellCtx, rc.id, "resident.turn_off", json.RawMessage(`{}`))
				return fmtOutcome(rc.env.norm, err)
			},
		},
	}

	outcomes := make([][]string, len(cols))
	for ci := range cols {
		outcomes[ci] = make([]string, len(rows))
	}
	sem := make(chan struct{}, 8)
	t.Run("cells", func(t *testing.T) {
		for ci, col := range cols {
			for ri, row := range rows {
				t.Run(col.name+"/"+row, func(t *testing.T) {
					t.Parallel()
					sem <- struct{}{}
					defer func() { <-sem }()
					rc := setupRulesRow(t, row, col.withAgreement, col.withMemory)
					outcomes[ci][ri] = col.run(t, rc)
				})
			}
		}
	})

	var b strings.Builder
	b.WriteString("# Resident Rules Matrix Golden\n")
	b.WriteString("# Rows: ordinary_root, child, slack_root, resident_on, resident_stopping, resident_off\n\n")
	for ci, col := range cols {
		fmt.Fprintf(&b, "## %s\n", col.name)
		for ri, row := range rows {
			fmt.Fprintf(&b, "  %-18s : %s\n", row, outcomes[ci][ri])
		}
		b.WriteByte('\n')
	}

	got := b.String()
	path := filepath.Join("testdata", "rules_golden.golden")
	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	wantBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s (run with -update to create): %v", path, err)
	}
	if got != string(wantBytes) {
		t.Fatalf("rules golden mismatch:\n%s", firstDiff(string(wantBytes), got))
	}
}
