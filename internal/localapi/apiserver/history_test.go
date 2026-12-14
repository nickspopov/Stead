package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// seedHistory writes 120 messages: two legacy owner rows, a completed run and a
// running run whose tool batches of one to four calls straddle every page edge.
func seedHistory(t *testing.T, d *daemon, conv string) (completed, running string) {
	t.Helper()
	ctx := context.Background()
	db := d.host.Store
	if _, err := db.AppendBatch(ctx, conv, []store.Message{{Role: "user", Text: "legacy one"}, {Role: "user", Text: "legacy two"}}); err != nil {
		t.Fatal(err)
	}
	count := 2
	call := 0
	steps := func(run string, until int) {
		for calls := 1; count < until; calls = calls%4 + 1 {
			batch := []store.Message{{Role: "assistant", Source: store.Source{Kind: "assistant"}, RunID: run}}
			var results []store.Message
			for i := 0; i < calls; i++ {
				call++
				id := fmt.Sprintf("call-%d", call)
				batch = append(batch, store.Message{Role: "assistant", ToolCallID: id, ToolName: "python_repl", Arguments: fmt.Sprintf(`{"code":"print(%d)"}`, call), Source: store.Source{Kind: "assistant"}, RunID: run})
				results = append(results, store.Message{Role: "tool", ToolCallID: id, ToolName: "python_repl", Text: fmt.Sprintf(`{"stdout":"%d\\n"}`, call), Source: store.Source{Kind: "tool"}, RunID: run})
			}
			if _, err := db.AppendBatch(ctx, conv, batch); err != nil {
				t.Fatal(err)
			}
			for _, result := range results {
				if _, err := db.AppendBatch(ctx, conv, []store.Message{result}); err != nil {
					t.Fatal(err)
				}
			}
			count += len(batch) + len(results)
		}
	}
	completed, _, err := db.StartRunMessage(ctx, conv, store.Message{Role: "user", Text: "first", Source: store.Source{Kind: "owner", Via: "local"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	count++
	steps(completed, 60)
	if err = db.FinishRun(ctx, completed, "completed", &store.Message{Role: "assistant", Text: "done", Source: store.Source{Kind: "assistant"}}); err != nil {
		t.Fatal(err)
	}
	count++
	running, _, err = db.StartRunMessage(ctx, conv, store.Message{Role: "user", Text: "[job nightly]\n\ncheck", Source: store.Source{Kind: "job", ID: "j1", Name: "nightly", JobKind: "cron"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	count++
	steps(running, 119)
	// The last call has no result yet: a running step at the end of history.
	if _, err = db.AppendBatch(ctx, conv, []store.Message{{Role: "assistant", ToolCallID: "call-open", ToolName: "python_repl", Arguments: `{"code":"wait()"}`, Source: store.Source{Kind: "assistant"}, RunID: running}}); err != nil {
		t.Fatal(err)
	}
	count++
	if count != 120 {
		t.Fatalf("seeded %d messages", count)
	}
	// Rows stored before provenance: no source, time or run.
	raw, err := sql.Open("sqlite", filepath.Join(d.home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err = raw.Exec(`UPDATE messages SET source='',created_ns=NULL,run_id=NULL WHERE conversation_id=? AND text LIKE 'legacy%'`, conv); err != nil {
		t.Fatal(err)
	}
	return completed, running
}

func TestHistoryPagesAreCompleteAcrossStepEdges(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "history-1", "")
	completed, running := seedHistory(t, d, conv)
	all, more, err := d.host.Store.MessagesAfter(ctx, conv, 0, 200, limits.MaxCodeBytes)
	if err != nil || more || len(all) != 120 {
		t.Fatalf("store has %d messages, more %v, err %v", len(all), more, err)
	}
	want := rows(all)

	for _, limit := range []int{1, 2, 3, 5, 7, 50} {
		var got []localapi.Row
		var after int64
		for pages := 0; ; pages++ {
			if pages > 200 {
				t.Fatalf("limit %d: after= does not advance", limit)
			}
			page, err := d.client.HistoryAfter(ctx, conv, after, limit)
			if err != nil {
				t.Fatal(err)
			}
			checkPageRuns(t, page.Rows, page.Runs)
			got = append(got, page.Rows...)
			if !page.HasMore {
				break
			}
			if page.NewestID <= after {
				t.Fatalf("limit %d: newest_id %d after %d", limit, page.NewestID, after)
			}
			after = page.NewestID
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit %d: after= pages differ from history (%d vs %d rows)", limit, len(got), len(want))
		}

		got = nil
		var before int64
		for {
			page, err := d.client.History(ctx, conv, before, limit)
			if err != nil {
				t.Fatal(err)
			}
			got = append(append([]localapi.Row{}, page.Rows...), got...)
			if !page.HasMore {
				break
			}
			before = page.OldestID
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("limit %d: before= pages differ from history (%d vs %d rows)", limit, len(got), len(want))
		}
	}

	// A result committed after its call was read arrives alone and coalesces by call_id.
	page, err := d.client.HistoryAfter(ctx, conv, 0, 50)
	for err == nil && page.HasMore {
		page, err = d.client.HistoryAfter(ctx, conv, page.NewestID, 50)
	}
	if err != nil {
		t.Fatal(err)
	}
	last := page.Rows[len(page.Rows)-1]
	if last.Step == nil || last.Step.CallID != "call-open" || last.Step.Status != localapi.StepRunning {
		t.Fatalf("last row = %+v", last)
	}
	ids, err := d.host.Store.AppendBatch(ctx, conv, []store.Message{{Role: "tool", ToolCallID: "call-open", ToolName: "python_repl", Text: `{"value":"1"}`, Source: store.Source{Kind: "tool"}, RunID: running}})
	if err != nil {
		t.Fatal(err)
	}
	tail, err := d.client.HistoryAfter(ctx, conv, page.NewestID, 50)
	if err != nil || len(tail.Rows) != 1 || tail.Rows[0].ID != ids[0] || tail.Rows[0].Step.CallID != "call-open" || tail.Rows[0].Step.Status != localapi.StepOK || tail.NewestID != ids[0] {
		t.Fatalf("tail = %+v err %v", tail, err)
	}

	// Snapshot.runs equals the stored runs referenced by its rows.
	snapshot, err := d.client.Snapshot(ctx, conv, 50)
	if err != nil {
		t.Fatal(err)
	}
	checkPageRuns(t, snapshot.Rows, snapshot.Runs)
	stored, err := d.host.Store.RecentRuns(ctx, conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]store.RunTiming{}
	for _, run := range stored {
		byID[run.RunID] = run
	}
	if len(snapshot.Runs) != 1 || snapshot.Runs[0].ID != running {
		t.Fatalf("snapshot runs = %+v, want only the running run %s", snapshot.Runs, running)
	}
	full, err := d.client.History(ctx, conv, 0, 50)
	for err == nil && full.HasMore {
		full, err = d.client.History(ctx, conv, full.OldestID, 50)
	}
	if err != nil || len(full.Runs) != 1 || full.Runs[0].ID != completed {
		t.Fatalf("oldest page runs = %+v err %v", full.Runs, err)
	}
	if full.Runs[0].FinalMessageID == 0 || snapshot.Runs[0].FinalMessageID != 0 {
		t.Fatalf("final message ids: completed %+v, running %+v", full.Runs[0], snapshot.Runs[0])
	}
	for _, page := range []localapi.HistoryPage{{Runs: snapshot.Runs}, tail, full} {
		for _, run := range page.Runs {
			s := byID[run.ID]
			if run.Status != s.Status || run.StartedAt == nil || run.StartedAt.UnixNano() != s.StartedNS || (run.Status == "running") != (run.FinishedAt == nil) {
				t.Fatalf("run %+v, stored %+v", run, s)
			}
		}
	}
	if byID[completed].Status != "completed" || byID[running].Status != "running" {
		t.Fatalf("stored runs = %+v", stored)
	}

	// Legacy rows carry no source, created_at or run_id on the wire.
	status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/history?after=0&limit=3", "")
	var wire struct {
		Rows []map[string]json.RawMessage `json:"rows"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &wire) != nil || len(wire.Rows) < 3 {
		t.Fatalf("history status %d: %s", status, body)
	}
	for i, row := range wire.Rows {
		_, source := row["source"]
		_, created := row["created_at"]
		_, run := row["run_id"]
		if legacy := i < 2; legacy == (source || created || run) {
			t.Fatalf("row %d: source %v created_at %v run_id %v: %s", i, source, created, run, body)
		}
	}
	if status, _ := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/history?after=1&before=9", ""); status != http.StatusBadRequest {
		t.Fatalf("after with before = %d", status)
	}
}

func TestMessageAppendedCarriesCommittedIDs(t *testing.T) {
	d := startDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conv := createLocal(t, d, "appended-1", "")
	updates := d.client.Subscribe(ctx, conv)
	awaitConnected(t, updates)
	if _, err := d.client.Submit(ctx, "appended-input", conv, "compute", localapi.ModeFollowUp); err != nil {
		t.Fatal(err)
	}
	type appended struct {
		id         int64
		role, call string
	}
	var got []appended
	for _, e := range collect(t, updates, conv) {
		if e.Kind == localapi.EventMessageAppended {
			var p localapi.MessagePayload
			if err := json.Unmarshal(e.Payload, &p); err != nil {
				t.Fatal(err)
			}
			got = append(got, appended{p.ID, p.Role, p.ToolCallID})
		}
	}
	stored, _, err := d.host.Store.MessagesAfter(ctx, conv, 0, 50, 100)
	if err != nil {
		t.Fatal(err)
	}
	var want []appended
	for _, m := range stored {
		want = append(want, appended{m.ID, m.Role, m.ToolCallID})
	}
	// user input, empty assistant text, tool call, tool result, final answer
	if len(want) != 5 || !reflect.DeepEqual(got, want) {
		t.Fatalf("message.appended %+v, stored %+v", got, want)
	}
}

// checkPageRuns asserts that runs lists exactly the runs referenced by rows.
func checkPageRuns(t *testing.T, rows []localapi.Row, runs []localapi.RunState) {
	t.Helper()
	referenced := map[string]bool{}
	for _, row := range rows {
		if row.RunID != "" {
			referenced[row.RunID] = true
			if row.CreatedAt == nil || row.Source == nil {
				t.Fatalf("run row without provenance: %+v", row)
			}
		}
	}
	listed := map[string]bool{}
	for _, run := range runs {
		listed[run.ID] = true
	}
	if !reflect.DeepEqual(referenced, listed) && len(referenced)+len(listed) > 0 {
		t.Fatalf("rows reference %v, runs list %v", referenced, listed)
	}
}
