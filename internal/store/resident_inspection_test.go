package store

import (
	"context"
	"strings"
	"testing"
)

func TestResidentInspectionPagesEveryRunAndFoldOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, _ := residentRunOther(t, s)
	var runs []string
	for i := range 60 {
		switch i % 4 {
		case 0:
			run, _ := residentRun(t, s, id, true, "", localOwner)
			finish(t, s, run, "private reply text")
			runs = append(runs, run)
		case 1:
			run, _ := residentRun(t, s, id, true, "task:beat"+string(rune('a'+i)), heartbeat)
			finish(t, s, run, " \n")
			runs = append(runs, run)
		case 2:
			run, _ := residentRun(t, s, id, true, "slack:l:"+string(rune('a'+i)), slackOwner)
			if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: id, Kind: "model", Status: "ok", StartedNS: 1, FinishedNS: 3, Detail: "p/m in=10 out=2 cache_read=7"}); err != nil {
				t.Fatal(err)
			}
			if err = s.RecordRunEvent(ctx, RunEvent{RunID: run, ConversationID: id, Kind: "host", Status: "error", StartedNS: 3, FinishedNS: 3, Detail: FailurePrefix + FailureModelProvider}); err != nil {
				t.Fatal(err)
			}
			if err = s.FinishRun(ctx, run, "failed", nil); err != nil {
				t.Fatal(err)
			}
			runs = append(runs, run)
		case 3:
			run, _ := residentRun(t, s, id, false, "", localOwner)
			finish(t, s, run, "draft")
			runs = append(runs, run)
		}
	}
	running, _ := residentRun(t, s, id, true, "", localOwner)
	runs = append(runs, running)

	var seen []InspectionRun
	var before int64
	pages := 0
	for {
		page, next, err := s.ResidentInspectionRuns(ctx, id, before, 25)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		seen = append(seen, page...)
		if next == 0 {
			break
		}
		before = next
	}
	if pages != 3 || len(seen) != len(runs) {
		t.Fatalf("%d pages, %d runs of %d", pages, len(seen), len(runs))
	}
	for i, r := range seen {
		if r.RunID != runs[len(runs)-1-i] || r.RunID == other {
			t.Fatalf("run %d is %s", i, r.RunID)
		}
	}
	byID := map[string]InspectionRun{}
	for _, r := range seen {
		byID[r.RunID] = r
	}
	if r := byID[running]; r.Status != "running" || r.FinishedNS != 0 || r.Inputs[0].Outcome != "running" {
		t.Fatalf("running %+v", r)
	}
	if r := byID[runs[0]]; r.Inputs[0].Audience != "local" || r.Inputs[0].Outcome != "replied" || r.FinalEmpty || r.FinalTargetID != r.Inputs[0].MessageID {
		t.Fatalf("auto local %+v", r)
	}
	if r := byID[runs[1]]; r.Inputs[0].Kind != "job" || r.Inputs[0].JobKind != "heartbeat" || r.Inputs[0].Audience != "" || !r.FinalEmpty || r.FinalTargetID != 0 {
		t.Fatalf("silent heartbeat %+v", r)
	}
	if r := byID[runs[2]]; r.Status != "failed" || r.Failure != FailureModelProvider || r.ModelCalls != 1 || r.FailedCalls != 0 || len(r.ModelEvents) != 1 || r.Inputs[0].Audience != "slack" {
		t.Fatalf("failed Slack %+v", r)
	}
	if r := byID[runs[3]]; r.Reply != "manual" || r.Inputs[0].Outcome != "unsent" {
		t.Fatalf("manual %+v", r)
	}

	rows, err := s.db.QueryContext(ctx, "SELECT id FROM messages WHERE conversation_id=? ORDER BY id", id)
	if err != nil {
		t.Fatal(err)
	}
	var messages []int64
	for rows.Next() {
		var m int64
		if err = rows.Scan(&m); err != nil {
			t.Fatal(err)
		}
		messages = append(messages, m)
	}
	rows.Close()
	var folds []int64
	for i := 0; i+1 < len(messages) && len(folds) < 30; i += 2 {
		r, err := s.AddFold(ctx, SummaryRecord{ConversationID: id, FromID: messages[i], ThroughID: messages[i+1], Text: "fold text é", Model: "p/m", CreatedNS: 1, Level: 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		folds = append(folds, r.ID)
	}
	if _, err = s.AddSummary(ctx, SummaryRecord{ConversationID: id, FromID: messages[0], ThroughID: messages[3], Text: "cumulative", CreatedNS: 1}, nil); err != nil {
		t.Fatal(err)
	}
	first, next, err := s.ResidentInspectionFolds(ctx, id, 0, 25)
	if err != nil || len(first) != 25 || next != first[24].ID || first[0].ID != folds[29] || first[0].TextBytes != len("fold text é") || first[0].FromNS == 0 {
		t.Fatalf("first fold page %d next %d %+v %v", len(first), next, first[0], err)
	}
	rest, next, err := s.ResidentInspectionFolds(ctx, id, next, 25)
	if err != nil || len(rest) != 5 || next != 0 || rest[4].ID != folds[0] {
		t.Fatalf("second fold page %d next %d %v", len(rest), next, err)
	}
	levels, err := s.FoldLevels(ctx, id, folds[:3])
	if err != nil || len(levels) != 1 || levels[1] != 3 {
		t.Fatalf("levels %v %v", levels, err)
	}
}

func residentRunOther(t *testing.T, s *Store) (string, string) {
	t.Helper()
	id := conversation(t, s)
	run, _, err := s.StartRunMessage(context.Background(), id, Message{Role: "user", Text: "x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return run, id
}

func TestResidentActivityReadsNewestOfEach(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := s.ResidentActivity(ctx, id); err != nil || a.LastRun != nil || a.LastInput != nil || a.LastAction != nil {
		t.Fatalf("empty %+v %v", a, err)
	}
	run, input := residentRun(t, s, id, false, "", localOwner)
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "a1", RunID: run, Kind: "message", Text: "secret"}); err != nil {
		t.Fatal(err)
	}
	finish(t, s, run, "")
	beat, _ := residentRun(t, s, id, true, "task:b", heartbeat)
	a, err := s.ResidentActivity(ctx, id)
	if err != nil || a.LastRun.RunID != beat || a.LastRun.Status != "running" || a.LastInput.MessageID != input || a.LastInput.Audience != "local" ||
		a.LastAction.Kind != "message" || a.LastAction.Text != "" || a.LastAction.TargetMessageID != input {
		t.Fatalf("%+v %+v %+v %v", a.LastRun, a.LastInput, a.LastAction, err)
	}
}

func TestResidentInspectionQueriesUseIndexes(t *testing.T) {
	s, _ := openTestStore(t)
	for query, index := range map[string]string{inspectionRunsQuery: "runs_conversation", inspectionFoldsQuery: "summaries_conversation"} {
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, "c", 1, 1)
		if err != nil {
			t.Fatal(err)
		}
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		rows.Close()
		plan := strings.Join(details, "\n")
		if !strings.Contains(plan, "INDEX "+index) || strings.Contains(plan, "SCAN") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("plan for %s:\n%s", index, plan)
		}
	}
}
