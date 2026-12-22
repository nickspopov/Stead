package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/slack"
	"github.com/nickspopov/stead/internal/store"
	"github.com/nickspopov/stead/internal/tasks"
)

func TestJobCommandsOccurrencesAndJobOccurredEvent(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "jobs-1", "")
	job, err := d.host.Tasks.Schedule(ctx, tasks.JobSpec{Name: "soon", Prompt: "tick", ConversationID: conv, Interval: time.Hour, At: time.Now().Add(-time.Minute), Timezone: "UTC", Source: "user"})
	if err != nil {
		t.Fatal(err)
	}
	listed := func() localapi.Job {
		t.Helper()
		list, err := d.client.Jobs(ctx, "")
		if err != nil || len(list.Jobs) != 1 {
			t.Fatalf("jobs %+v err=%v", list, err)
		}
		return list.Jobs[0]
	}
	// The scheduler admits the overdue occurrence; the route lists it newest first.
	deadline := time.Now().Add(10 * time.Second)
	var occurrences localapi.OccurrenceList
	for len(occurrences.Occurrences) == 0 {
		if occurrences, err = d.client.Occurrences(ctx, job.ID); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("no occurrence admitted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if occurrences.JobID != job.ID || occurrences.Occurrences[0].ID == "" {
		t.Fatalf("occurrences %+v", occurrences)
	}
	if _, err = d.client.Occurrences(ctx, "missing"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("missing job occurrences err=%v", err)
	}
	for _, step := range []struct {
		request, kind      string
		enabled, cancelled bool
	}{{"job-pause", localapi.CommandJobPause, false, false}, {"job-resume", localapi.CommandJobResume, true, false}, {"job-cancel", localapi.CommandJobCancel, false, true}} {
		receipt, err := d.client.ControlJob(ctx, step.request, step.kind, job.ID)
		if err != nil || receipt.Status != localapi.ReceiptSettled || receipt.Type != step.kind || receipt.ConversationID != conv {
			t.Fatalf("%s receipt %+v err=%v", step.kind, receipt, err)
		}
		if j := listed(); j.Enabled != step.enabled || j.Cancelled != step.cancelled {
			t.Fatalf("%s job %+v", step.kind, j)
		}
	}
	if _, err = d.client.ControlJob(ctx, "job-resume-2", localapi.CommandJobResume, job.ID); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("resume cancelled err=%v", err)
	}
	if status, apiErr := post(t, d, `{"request_id":"job-x","type":"job.pause","conversation_id":"`+conv+`","payload":{"job_id":"`+job.ID+`"}}`); status != http.StatusBadRequest {
		t.Fatalf("job command with conversation_id status %d %+v", status, apiErr)
	}

	events := rawEvents(t, d.socket, "")
	time.Sleep(100 * time.Millisecond) // let the handler subscribe
	d.host.JobOccurred(ctx, tasks.Occurrence{ID: "occ-sse", JobID: job.ID, ConversationID: conv, Status: "completed"})
	for {
		event := nextEvent(t, events)
		if event.Kind != localapi.EventJobOccurred {
			continue
		}
		var p localapi.JobPayload
		if json.Unmarshal(event.Payload, &p) != nil || p.OccurrenceID != "occ-sse" || p.JobID != job.ID || p.Status != "completed" || event.ConversationID != conv || event.ProfileID != localapi.DefaultProfile {
			t.Fatalf("job.occurred %+v %+v", event, p)
		}
		break
	}
}

func TestRenameCommandLocalOnly(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "rename-1", "")
	receipt, err := d.client.Rename(ctx, "rename-req-1", conv, "renamed")
	if err != nil || receipt.Status != localapi.ReceiptSettled || receipt.Type != localapi.CommandConversationRename {
		t.Fatalf("rename %+v err=%v", receipt, err)
	}
	list, err := d.client.Conversations(ctx, "", 0, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range list.Conversations {
		found = found || c.ID == conv && c.Title == "renamed"
	}
	if !found {
		t.Fatalf("renamed title missing in %+v", list.Conversations)
	}
	slackConversation, err := d.host.Engine.StartConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(d.home, "slack.sqlite")
	s, err := slack.New(slack.Config{BotToken: "xoxb-test", AppToken: "xapp-test", OwnerUserID: "U1", WorkspaceID: "T1", DBPath: path}, d.host.Engine)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`INSERT INTO routes(id,conversation,channel,thread) VALUES('r1',?,'D1','1.0')`, slackConversation); err != nil {
		t.Fatal(err)
	}
	// A Slack root is writable locally; one outside the session catalog cannot be renamed.
	if slackList, err := d.client.Conversations(ctx, localapi.OriginSlack, 0, ""); err != nil || len(slackList.Conversations) != 1 || !slackList.Conversations[0].Writable {
		t.Fatalf("Slack root %+v %v", slackList, err)
	}
	if status, apiErr := post(t, d, `{"request_id":"rename-slack","type":"conversation.rename","conversation_id":"`+slackConversation+`","payload":{"name":"x"}}`); status != http.StatusUnprocessableEntity || apiErr.Code != localapi.CodeUnsupported {
		t.Fatalf("rename Slack root status %d %+v", status, apiErr)
	}
	if status, _ := post(t, d, `{"request_id":"rename-empty","type":"conversation.rename","conversation_id":"`+conv+`","payload":{"name":" "}}`); status != http.StatusBadRequest {
		t.Fatalf("empty name status %d", status)
	}
}

func TestSearchReturnsBoundedSnippetsNewestFirst(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	a, b := createLocal(t, d, "search-a", ""), createLocal(t, d, "search-b", "")
	long := strings.Repeat("界", 400) + " the NEEDLE is here " + strings.Repeat("x", 2000)
	if _, err := d.host.Store.AppendBatch(ctx, a, []store.Message{{Role: "user", Text: "an old needle"}, {Role: "assistant", Text: "no match"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.host.Store.AppendBatch(ctx, b, []store.Message{{Role: "assistant", Text: long}}); err != nil {
		t.Fatal(err)
	}
	results, err := d.client.Search(ctx, "needle", 0)
	if err != nil || len(results.Hits) != 2 {
		t.Fatalf("search %+v err=%v", results, err)
	}
	newest, oldest := results.Hits[0], results.Hits[1]
	if newest.ConversationID != b || oldest.ConversationID != a || newest.MessageID <= oldest.MessageID || oldest.Snippet.Text != "an old needle" || oldest.Snippet.Truncated {
		t.Fatalf("order/short hit %+v", results.Hits)
	}
	if !newest.Snippet.Truncated || newest.Snippet.Bytes != len(long) || len(newest.Snippet.Text) > snippetBytes || !strings.Contains(newest.Snippet.Text, "NEEDLE") || !strings.Contains(long, newest.Snippet.Text) {
		t.Fatalf("long snippet %+v", newest.Snippet)
	}
	if one, err := d.client.Search(ctx, "needle", 1); err != nil || len(one.Hits) != 1 || one.Hits[0].ConversationID != b {
		t.Fatalf("limit 1 %+v err=%v", one, err)
	}
	for _, query := range []string{"", "?q=x&limit=51"} {
		if status, _ := raw(t, d, http.MethodGet, "/v1/profiles/default/search"+query, ""); status != http.StatusBadRequest {
			t.Fatalf("search %q status %d", query, status)
		}
	}
}

func TestMemorySearch(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if err := d.host.Memory.Write(ctx, "notes/deploy.md", "# Deploy\n\nThe release uses a detached cutover script.\n", "Add deploy note"); err != nil {
		t.Fatal(err)
	}
	results, err := d.client.MemorySearch(ctx, "Detached", "")
	if err != nil || results.Revision == "" || len(results.Matches) != 1 || results.Matches[0].Path != "notes/deploy.md" || !strings.Contains(results.Matches[0].Snippet.Text, "detached") {
		t.Fatalf("memory search %+v err=%v", results, err)
	}
	if empty, err := d.client.MemorySearch(ctx, "absent-term", results.Revision); err != nil || len(empty.Matches) != 0 {
		t.Fatalf("no match %+v err=%v", empty, err)
	}
	// Several words match as in memory.search; a match only in the path has no snippet.
	if err := d.host.Memory.Write(ctx, "notes/cutover.md", "Unrelated text.\n", "Add cutover note"); err != nil {
		t.Fatal(err)
	}
	words, err := d.client.MemorySearch(ctx, "cutov RELEASE", "")
	if err != nil || len(words.Matches) != 2 || words.Matches[0].Path != "notes/deploy.md" || words.Matches[0].Snippet.Text != "The release uses a detached cutover script." || words.Matches[1].Path != "notes/cutover.md" || words.Matches[1].Snippet.Text != "" {
		t.Fatalf("several words %+v err=%v", words, err)
	}
	var many []string
	for i := range 65 {
		many = append(many, strconv.Itoa(i))
	}
	if status, _ := raw(t, d, http.MethodGet, "/v1/profiles/default/memory/search?q="+strings.Join(many, "+"), ""); status != http.StatusBadRequest {
		t.Fatalf("too many words status %d", status)
	}
	if status, _ := raw(t, d, http.MethodGet, "/v1/profiles/default/memory/search?q=x&revision="+strings.Repeat("0", 40), ""); status != http.StatusNotFound {
		t.Fatalf("unknown revision status %d", status)
	}
}

func TestMemoryStats(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if err := d.host.Memory.Write(ctx, "notes/deploy.md", "# Deploy\n", "Add deploy note"); err != nil {
		t.Fatal(err)
	}
	stats, err := d.client.MemoryStats(ctx, "")
	if err != nil || stats.Revision == "" || len(stats.Days) != 30 || stats.Total != len(stats.Entries) {
		t.Fatalf("memory stats %+v err=%v", stats, err)
	}
	i := slices.IndexFunc(stats.Entries, func(e localapi.MemoryStat) bool { return e.Path == "notes/deploy.md" })
	if i < 0 || stats.Entries[i].Reads != 0 || stats.Entries[i].LastEdited == 0 || stats.Entries[i].AlwaysLoaded {
		t.Fatalf("entries %+v", stats.Entries)
	}
	status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/memory/stats?revision="+stats.Revision, "")
	if status != http.StatusOK || strings.Contains(string(body), "last_read") {
		t.Fatalf("pinned status %d body %s", status, body)
	}
	for path, want := range map[string]int{
		"/v1/profiles/default/memory/stats?revision=HEAD":                       http.StatusBadRequest,
		"/v1/profiles/default/memory/stats?revision=" + strings.Repeat("0", 40): http.StatusNotFound,
		"/v1/profiles/other/memory/stats":                                       http.StatusNotFound,
	} {
		if status, _ := raw(t, d, http.MethodGet, path, ""); status != want {
			t.Errorf("%s status %d, want %d", path, status, want)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(d.home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(`DROP TABLE memory_reads`); err != nil {
		t.Fatal(err)
	}
	status, body = raw(t, d, http.MethodGet, "/v1/profiles/default/memory/stats?revision="+stats.Revision, "")
	if status != http.StatusInternalServerError || strings.Contains(string(body), "memory_reads") {
		t.Fatalf("database failure: %d %s", status, body)
	}
}
