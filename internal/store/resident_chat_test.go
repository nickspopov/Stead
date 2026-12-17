package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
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
		chatInputsQuery:       "messages_resident_chat",
		chatInputsAfterQuery:  "messages_resident_chat",
		chatFinalsQuery:       "runs_resident_final",
		chatFinalsAfterQuery:  "runs_resident_final",
		localFinalQuery:       "runs_resident_local",
		chatActionsQuery:      "resident_actions_time",
		chatActionsAfterQuery: "resident_actions_time",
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

func chatKeys(entries []ResidentChatEntry) []string {
	var keys []string
	for _, e := range entries {
		switch e.Kind {
		case "input":
			keys = append(keys, "m:"+strconv.FormatInt(e.MessageID, 10))
		case "final":
			keys = append(keys, "f:"+strconv.FormatInt(e.MessageID, 10))
		default:
			keys = append(keys, "a:"+strconv.FormatInt(e.ActionSeq, 10))
		}
	}
	return keys
}

// Around and after windows are slices of the full Chat order: around any
// item it is in the window, after-paging walks every position once, and
// keys that are no Chat item of the conversation are not found.
func TestResidentChatAroundAndAfter(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, input := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "a")
	beat, beatInput := residentRun(t, s, id, false, "task:beat", heartbeat)
	for i := range 5 {
		if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "x" + strconv.Itoa(i), RunID: beat, Kind: "message", Text: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	finish(t, s, beat, "")
	manual, _ := residentRun(t, s, id, false, "", localOwner)
	reaction, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "r", RunID: manual, Kind: "reaction", Text: "eyes", TargetMessageID: input})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, manual, "draft")
	var unsent int64
	if err = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", manual).Scan(&unsent); err != nil {
		t.Fatal(err)
	}
	run, _ = residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "b")
	all := chatAll(t, s, id, 50)
	keys := chatKeys(all)
	for _, limit := range []int{1, 2, 3, 50} {
		for i, key := range keys {
			if key == "a:"+strconv.FormatInt(reaction.Seq, 10) {
				continue
			}
			w, err := s.ResidentChatAround(ctx, id, key, limit)
			if err != nil {
				t.Fatalf("around %s: %v", key, err)
			}
			got := chatKeys(w.Entries)
			at := slices.Index(got, key)
			if at < 0 || len(got) > limit || !slices.Equal(got, keys[i-at:i-at+len(got)]) {
				t.Fatalf("around %s limit %d: %v of %v", key, limit, got, keys)
			}
			if w.HasOlder != (i-at > 0) || w.HasNewer != (i-at+len(got) < len(keys)) {
				t.Fatalf("around %s limit %d: older %v newer %v", key, limit, w.HasOlder, w.HasNewer)
			}
		}
		w, err := s.ResidentChatAround(ctx, id, keys[0], 1)
		if err != nil {
			t.Fatal(err)
		}
		walked := chatKeys(w.Entries)
		for w.HasNewer {
			if w, err = s.ResidentChatAfter(ctx, id, w.Newer, limit); err != nil {
				t.Fatal(err)
			}
			walked = append(walked, chatKeys(w.Entries)...)
		}
		if !slices.Equal(walked, keys) {
			t.Fatalf("after limit %d: %v, want %v", limit, walked, keys)
		}
	}
	ordinary := conversation(t, s)
	for _, key := range []string{"m:" + strconv.FormatInt(beatInput, 10), "f:" + strconv.FormatInt(unsent, 10), "a:" + strconv.FormatInt(reaction.Seq, 10), "m:999999", "f:x", "q:1", "", "f:0", strings.Replace(keys[0], ":", ":0", 1), strings.Replace(keys[0], ":", ":+", 1)} {
		if _, err := s.ResidentChatAround(ctx, id, key, 10); !errors.Is(err, ErrNotFound) {
			t.Fatalf("around %q: %v", key, err)
		}
	}
	if _, err := s.ResidentChatAround(ctx, ordinary, keys[0], 10); !errors.Is(err, ErrNotFound) {
		t.Fatalf("around in another conversation: %v", err)
	}
}

// Quotes name the answered input or the replied-to agent message by point
// lookups; message actions carry their artifacts in order, evicted included.
func TestResidentChatDetails(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("é", 250)
	run, input, err := s.StartResidentRunMessage(ctx, id, Message{Role: "user", Text: "first line\nsecond " + long, Source: localOwner}, "", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	video, err := s.PublishArtifact(ctx, Artifact{ConversationID: id, ToolCallID: "c1", RunID: run, Name: "clip.mp4"}, bytes.NewReader(mp4(100, 'v')))
	if err != nil {
		t.Fatal(err)
	}
	picture, err := s.PublishArtifact(ctx, Artifact{ConversationID: id, ToolCallID: "c1", RunID: run, Name: "p.png"}, bytes.NewReader([]byte("\x89PNG\r\n\x1a\n0000")))
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, run, "final answer")
	job, _ := residentRun(t, s, id, false, "task:job", heartbeat)
	action, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a1", RunID: job, Kind: "message", Text: "look", TargetMessageID: input, Artifacts: []int64{picture.ID, video.ID}})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, job, "")
	peerRun, peer := residentRun(t, s, id, true, "slack:l:9", slackPeer)
	finish(t, s, peerRun, "to the peer")
	execTestSQL(t, s, "UPDATE artifacts SET evicted=1 WHERE id="+strconv.FormatInt(video.ID, 10))
	var final int64
	if err = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", run).Scan(&final); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"a:" + strconv.FormatInt(action.Seq, 10), "f:" + strconv.FormatInt(final, 10)} {
		next, _ := residentRun(t, s, id, true, "", Source{Kind: "owner", Via: "local", ReplyTo: target})
		finish(t, s, next, "ok")
	}
	entries := chatAll(t, s, id, 50)
	if err = s.ResidentChatDetails(ctx, id, entries); err != nil {
		t.Fatal(err)
	}
	excerpt := "first line second " + strings.Repeat("é", 200-len([]rune("first line second "))) + "…"
	want := map[string]ResidentChatQuote{
		"message": {Key: "m:" + strconv.FormatInt(input, 10), Author: "owner", Text: excerpt},
		"final":   {Key: "m:" + strconv.FormatInt(input, 10), Author: "owner", Text: excerpt},
	}
	var replies []ResidentChatQuote
	for _, e := range entries {
		switch {
		case e.TargetMessageID == peer:
			if e.Quote == nil || e.Quote.Author != "peer" {
				t.Fatalf("peer quote %+v", e.Quote)
			}
		case e.Kind == "input" && e.MessageID != input && e.MessageID != peer:
			replies = append(replies, *e.Quote)
		case e.Kind == "input":
			if e.Quote != nil {
				t.Fatalf("plain input quote %+v", e.Quote)
			}
		case e.TargetMessageID == input:
			if *e.Quote != want[e.Kind] {
				t.Fatalf("%s quote %+v", e.Kind, *e.Quote)
			}
		}
		if e.Kind == "message" && (len(e.Artifacts) != 2 || e.Artifacts[0].ID != picture.ID || e.Artifacts[1].ID != video.ID || e.Artifacts[0].Evicted || !e.Artifacts[1].Evicted) {
			t.Fatalf("artifacts %+v", e.Artifacts)
		}
	}
	if !slices.Equal(replies, []ResidentChatQuote{{Key: "a:" + strconv.FormatInt(action.Seq, 10), Author: "agent", Text: "look"}, {Key: "f:" + strconv.FormatInt(final, 10), Author: "agent", Text: "final answer"}}) {
		t.Fatalf("reply quotes %+v", replies)
	}
}

// Artifacts of an action are live images or videos of its conversation, only
// on a local message; a repeat of a recorded action returns it even after
// its artifacts were evicted.
func TestResidentActionArtifacts(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	publish := func(conversation string) int64 {
		t.Helper()
		a, err := s.PublishArtifact(ctx, Artifact{ConversationID: conversation, ToolCallID: "c", RunID: run, Name: "v.mp4"}, bytes.NewReader(mp4(100, byte(len(conversation)))))
		if err != nil {
			t.Fatal(err)
		}
		return a.ID
	}
	own, foreign, gone := publish(id), publish(conversation(t, s)), publish(id+"x")
	execTestSQL(t, s, "UPDATE artifacts SET conversation_id='"+id+"', evicted=1 WHERE id="+strconv.FormatInt(gone, 10))
	for name, artifacts := range map[string][]int64{"foreign": {foreign}, "evicted": {gone}, "unknown": {999}} {
		if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: name, RunID: run, Kind: "message", Text: "x", Artifacts: artifacts}); !errors.Is(err, ErrInvalidState) {
			t.Fatalf("%s artifact: %v", name, err)
		}
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "react", RunID: run, Kind: "reaction", Text: "eyes", Artifacts: []int64{own}}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("reaction with artifacts: %v", err)
	}
	recorded, created, err := s.RecordResidentAction(ctx, ResidentAction{ID: "show", RunID: run, Kind: "message", Text: "look", Artifacts: []int64{own}})
	if err != nil || !created || !slices.Equal(recorded.Artifacts, []int64{own}) {
		t.Fatalf("record %+v %v %v", recorded, created, err)
	}
	execTestSQL(t, s, "UPDATE artifacts SET evicted=1 WHERE id="+strconv.FormatInt(own, 10))
	if again, created, err := s.RecordResidentAction(ctx, ResidentAction{ID: "show", RunID: run, Kind: "message", Text: "look", Artifacts: []int64{own}}); err != nil || created || again.Seq != recorded.Seq || !slices.Equal(again.Artifacts, []int64{own}) {
		t.Fatalf("repeat after eviction %+v %v %v", again, created, err)
	}
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "show", RunID: run, Kind: "message", Text: "look"}); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("repeat without artifacts: %v", err)
	}
	slackRun, slackInput := residentRun(t, s, id, true, "slack:l:1", slackOwner)
	live := publish(id)
	if _, _, err = s.RecordResidentAction(ctx, ResidentAction{ID: "slack", RunID: slackRun, Kind: "message", Text: "x", TargetMessageID: slackInput, Artifacts: []int64{live}}); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "artifacts play only in the local Chat; Slack replies carry text only") {
		t.Fatalf("Slack reply with artifacts: %v", err)
	}
	if got, err := s.ResidentActionByID(ctx, id, "show"); err != nil || got.Text != "look" || !slices.Equal(got.Artifacts, []int64{own}) {
		t.Fatalf("read action %+v %v", got, err)
	}
	if _, err := s.ResidentActionByID(ctx, conversation(t, s), "show"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("action read from another conversation: %v", err)
	}
}

// An owner row's reply link resolves to the agent's text when history is
// read; a stale link reads as none.
func TestMessagesResolveReplyLinks(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "final")
	job, _ := residentRun(t, s, id, false, "task:job", heartbeat)
	action, _, err := s.RecordResidentAction(ctx, ResidentAction{ID: "a1", RunID: job, Kind: "message", Text: "explicit"})
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, job, "")
	var final int64
	if err = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", run).Scan(&final); err != nil {
		t.Fatal(err)
	}
	want := map[string]*ReplyTarget{
		"a:" + strconv.FormatInt(action.Seq, 10): {ActionID: "a1", Text: "explicit"},
		"f:" + strconv.FormatInt(final, 10):      {MessageID: final, Text: "final"},
		"f:999999":                               nil,
	}
	rows := map[int64]string{}
	for key := range want {
		next, message := residentRun(t, s, id, true, "", Source{Kind: "owner", Via: "local", ReplyTo: key})
		finish(t, s, next, "")
		rows[message] = key
	}
	messages, err := s.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if key, ok := rows[m.ID]; ok {
			if !reflect.DeepEqual(m.Reply, want[key]) {
				t.Fatalf("%s resolved to %+v", key, m.Reply)
			}
			one, err := s.ConversationMessage(ctx, id, m.ID)
			if err != nil || !reflect.DeepEqual(one.Reply, want[key]) {
				t.Fatalf("%s read alone %+v %v", key, one.Reply, err)
			}
		} else if m.Reply != nil {
			t.Fatalf("row %d resolved %+v", m.ID, m.Reply)
		}
	}
}
