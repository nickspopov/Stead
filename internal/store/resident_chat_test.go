package store

import (
	"context"
	"strings"
	"testing"
)

func chatAll(t *testing.T, s *Store, id string, limit int) []ResidentChatEntry {
	t.Helper()
	var all []ResidentChatEntry
	var before ResidentChatCursor
	for {
		page, next, more, err := s.ResidentChat(context.Background(), id, before, limit)
		if err != nil {
			t.Fatal(err)
		}
		all = append(page, all...)
		if !more {
			return all
		}
		before = next
	}
}

func chatKinds(entries []ResidentChatEntry) string {
	var out []string
	for _, e := range entries {
		out = append(out, e.Kind+"/"+e.Audience)
	}
	return strings.Join(out, " ")
}

func localMark(t *testing.T, s *Store, id string) [2]int64 {
	t.Helper()
	final, seq, err := s.ResidentLocalReply(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return [2]int64{final, seq}
}

func TestResidentChatShowsOnlyCommunication(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if mark := localMark(t, s, id); mark != [2]int64{} {
		t.Fatalf("empty Resident mark %v", mark)
	}
	// Auto local: input and selected final, the mark moves to the final.
	run, local := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "hello back")
	after := localMark(t, s, id)
	if after[0] == 0 || after[1] != 0 {
		t.Fatalf("auto local mark %v", after)
	}
	// Three silent heartbeats, one with unsent text, a child notice and a
	// host-event owner row: no Chat entry, the mark stays.
	for i, source := range []Source{heartbeat, heartbeat, heartbeat, {Kind: "subagent", Name: "c", Status: "completed"}, {Kind: "owner", Via: "local", Event: "attachment-update"}} {
		beat, _ := residentRun(t, s, id, true, "task:w"+string(rune('a'+i)), source)
		finish(t, s, beat, map[bool]string{true: "", false: "beat notes"}[i < 2])
	}
	if got := chatKinds(chatAll(t, s, id, 50)); got != "input/local final/local" {
		t.Fatalf("after heartbeats: %s", got)
	}
	if mark := localMark(t, s, id); mark != after {
		t.Fatalf("heartbeats moved the mark %v -> %v", after, mark)
	}
	// Manual local: the final is not selected and its text never appears.
	manual, _ := residentRun(t, s, id, false, "", localOwner)
	finish(t, s, manual, "secret draft")
	// Auto Slack: Slack audience, the mark stays, the final carries its key.
	slackRun, slackInput := residentRun(t, s, id, true, "slack:l:1", slackOwner)
	finish(t, s, slackRun, "posted")
	if mark := localMark(t, s, id); mark != after {
		t.Fatalf("manual or Slack moved the mark %v -> %v", after, mark)
	}
	// A later job run answers both earlier inputs explicitly.
	job, _ := residentRun(t, s, id, false, "task:job", Source{Kind: "job", Name: "j"})
	slackAction, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a1", RunID: job, Kind: "message", Text: "result", TargetMessageID: slackInput})
	if err != nil {
		t.Fatal(err)
	}
	if mark := localMark(t, s, id); mark != after {
		t.Fatalf("Slack action moved the mark %v -> %v", after, mark)
	}
	localAction, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a2", RunID: job, Kind: "message", Text: "done", TargetMessageID: local})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, job, "job notes")
	if mark := localMark(t, s, id); mark != [2]int64{after[0], localAction.Seq} {
		t.Fatalf("local action mark %v", mark)
	}
	entries := chatAll(t, s, id, 50)
	if got := chatKinds(entries); got != "input/local final/local input/local input/slack final/slack message/slack message/local" {
		t.Fatalf("chat %s", got)
	}
	for _, e := range entries {
		if strings.Contains(e.Text, "secret") || strings.Contains(e.Text, "notes") {
			t.Fatalf("unsent text surfaced: %+v", e)
		}
	}
	if e := entries[2]; e.Outcome != "unsent" || e.RunID != manual {
		t.Fatalf("manual input %+v", e)
	}
	if e := entries[0]; e.Outcome != "replied" || e.InputKey != "" {
		t.Fatalf("local input %+v", e)
	}
	if e := entries[4]; e.InputKey != "slack:l:1" || e.TargetMessageID != slackInput || e.Text != "posted" {
		t.Fatalf("slack final %+v", e)
	}
	if e := entries[5]; e.ActionID != slackAction.ID || e.InputKey != "slack:l:1" || e.TargetMessageID != slackInput || e.RunID != job {
		t.Fatalf("delayed slack action %+v", e)
	}
	if e := entries[6]; e.InputKey != "" || e.TargetMessageID != local {
		t.Fatalf("delayed local action %+v", e)
	}
	ordinary := conversation(t, s)
	plain, _, err := s.StartRunMessage(ctx, ordinary, Message{Role: "user", Text: "x", Source: localOwner}, "")
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, plain, "y")
	if got := chatAll(t, s, ordinary, 50); len(got) != 0 {
		t.Fatalf("ordinary chat %+v", got)
	}
}

func TestResidentChatPagesEveryPositionOnce(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "a")
	// An action-only range longer than a page.
	job, _ := residentRun(t, s, id, false, "task:job", heartbeat)
	for i := range 7 {
		if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "x" + string(rune('0'+i)), RunID: job, Kind: "message", Text: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, s, job, "")
	run, _ = residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "b")
	want := chatKinds(chatAll(t, s, id, 50))
	if strings.Count(want, "message/local") != 7 || strings.Count(want, "input/local") != 2 {
		t.Fatalf("full %s", want)
	}
	for _, limit := range []int{1, 2, 3} {
		if got := chatKinds(chatAll(t, s, id, limit)); got != want {
			t.Fatalf("limit %d: %s, want %s", limit, got, want)
		}
	}
	page, _, more, err := s.ResidentChat(ctx, id, ResidentChatCursor{}, 2)
	if err != nil || !more || len(page) != 2 {
		t.Fatalf("newest page %d %v %v", len(page), more, err)
	}
}

// The Chat reads use their partial indexes, so silent heartbeat rows and
// Slack finals are never walked.
func TestResidentChatQueriesUseIndexes(t *testing.T) {
	s, _ := openTestStore(t)
	plan := func(query string) string {
		t.Helper()
		args := []any{"c", 1, 1, 1, 1}
		if strings.Count(query, "?") == 1 {
			args = args[:1]
		}
		rows, err := s.db.Query("EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(details, "\n")
	}
	for query, index := range map[string]string{
		chatInputsQuery:  "messages_resident_chat",
		chatFinalsQuery:  "runs_resident_final",
		localFinalQuery:  "runs_resident_local",
		chatActionsQuery: "resident_actions_time",
		"SELECT COALESCE(MAX(seq),0) FROM resident_actions WHERE conversation_id=? AND audience='local'": "resident_actions_local",
	} {
		if got := plan(query); !strings.Contains(got, "INDEX "+index) {
			t.Fatalf("plan without %s:\n%s", index, got)
		}
	}
}

// The local mark is the highest local final row, materialized at finish:
// many newer Slack finals and an earlier finish time do not change it.
func TestResidentLocalReplyIsHighestLocalFinal(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "first")
	last, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, last, "second")
	var want int64
	if err = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", last).Scan(&want); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, "UPDATE runs SET finished_ns=1 WHERE id='"+last+"'")
	for i := range 50 {
		slackRun, _ := residentRun(t, s, id, true, "slack:l:"+string(rune('A'+i)), slackOwner)
		finish(t, s, slackRun, "posted")
	}
	if mark := localMark(t, s, id); mark != [2]int64{want, 0} {
		t.Fatalf("mark %v, want final %d", mark, want)
	}
}

// A store whose runs predate final_audience is filled once on open.
func TestResidentFinalAudienceMigration(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "local")
	slackRun, _ := residentRun(t, s, id, true, "slack:l:1", slackOwner)
	finish(t, s, slackRun, "posted")
	want := localMark(t, s, id)
	before := chatKinds(chatAll(t, s, id, 50))
	execTestSQL(t, s, "DROP INDEX runs_resident_local")
	execTestSQL(t, s, "ALTER TABLE runs DROP COLUMN final_audience")
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if mark := localMark(t, reopened, id); mark != want || want[0] == 0 {
		t.Fatalf("migrated mark %v, want %v", mark, want)
	}
	if got := chatKinds(chatAll(t, reopened, id, 50)); got != before {
		t.Fatalf("migrated chat %s, want %s", got, before)
	}
}
