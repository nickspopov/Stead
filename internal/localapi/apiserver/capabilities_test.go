package apiserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

func createLocal(t *testing.T, d *daemon, requestID, cwd string) string {
	t.Helper()
	receipt, err := d.client.CreateConversation(context.Background(), requestID, localapi.CreateConversationPayload{Name: requestID, CWD: cwd})
	if err != nil {
		t.Fatal(err)
	}
	return receipt.ConversationID
}

func TestContentPagesReassembleUTF8(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "content-1", "")
	// 300 KiB of mixed 1-, 3- and 4-byte characters: page cuts land inside runes.
	var b strings.Builder
	for b.Len() < 300<<10 {
		b.WriteString("a界🙂")
	}
	big := b.String()
	code := strings.Repeat("x = '界'\n", 9000)
	result, _ := json.Marshal(map[string]string{"stdout": big})
	ids, err := d.host.Store.AppendBatch(ctx, conv, []store.Message{
		{Role: "assistant", Text: big},
		{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: string(must(json.Marshal(map[string]string{"code": code})))},
		{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: string(result)},
		{Role: "tool", ToolCallID: "c2", ToolName: "python_repl", Text: "kernel crashed: " + big},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id    int64
		field string
		want  string
	}{{ids[0], "text", big}, {ids[1], "code", code}, {ids[2], "stdout", big}, {ids[3], "error", "kernel crashed: " + big}} {
		got, err := d.client.FullContent(ctx, conv, c.id, c.field)
		if err != nil || got != c.want {
			t.Fatalf("%s: %d of %d bytes, err %v", c.field, len(got), len(c.want), err)
		}
	}
	page, err := d.client.Content(ctx, conv, ids[0], "text", 0, 0)
	if err != nil || len(page.Text) > localapi.MaxContentPageBytes || page.NextOffset == nil || page.Bytes != len(big) || !utf8.ValidString(page.Text) {
		t.Fatalf("first page: %d bytes next=%v err=%v", len(page.Text), page.NextOffset, err)
	}
	// Small limits never split a character, and a limit below one character returns it whole.
	for offset, pages := 0, 0; pages < 50; pages++ {
		page, err = d.client.Content(ctx, conv, ids[0], "text", offset, 5)
		if err != nil || !utf8.ValidString(page.Text) || page.Text == "" || !strings.HasPrefix(big[offset:], page.Text) {
			t.Fatalf("page at %d = %q err=%v", offset, page.Text, err)
		}
		offset = *page.NextOffset
	}
	if page, err = d.client.Content(ctx, conv, ids[0], "text", 1, 1); err != nil || page.Text != "界" {
		t.Fatalf("one-byte limit = %q err=%v", page.Text, err)
	}
	if _, err = d.client.Content(ctx, conv, ids[0], "text", 2, 0); apiCode(err) != localapi.CodeInvalidRequest {
		t.Fatalf("mid-rune offset err=%v", err)
	}
	other := createLocal(t, d, "content-2", "")
	if _, err = d.client.Content(ctx, other, ids[0], "text", 0, 0); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("message of another conversation err=%v", err)
	}
	if status, _ := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/messages/1/content?field=images", ""); status != http.StatusBadRequest {
		t.Fatalf("unknown field status %d", status)
	}
}

func must(data []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return data
}

func TestContextRouteAndCompactCommand(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	if err := d.host.Engine.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	conv := createLocal(t, d, "ctx-1", "")
	// Same code path and same home as `stead context status`.
	cliStatus := func() engine.CompactionStatus {
		db, err := store.OpenReadOnly(filepath.Join(d.home, "state.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		status, err := (&engine.Engine{Store: db}).CompactionStatus(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		return status
	}
	state, err := d.client.Context(ctx, conv)
	cli := cliStatus()
	if err != nil || state.Status != cli.Status || state.Pending != cli.Pending || state.LastAttempt != nil || cli.LastAttempt != nil {
		t.Fatalf("idle context %+v cli %+v err=%v", state, cli, err)
	}
	if state.Budget.InputLimit <= 0 || state.Budget.EstimatedInputTokens <= 0 || state.CurrentManifest.MemorySHA == "" {
		t.Fatalf("budget/manifest %+v", state)
	}
	receipt, err := d.client.Compact(ctx, "compact-1", conv, "keep the API decisions")
	if err != nil || receipt.Status != localapi.ReceiptSettled || receipt.Type != localapi.CommandContextCompact {
		t.Fatalf("compact receipt %+v err=%v", receipt, err)
	}
	if again, err := d.client.Compact(ctx, "compact-1", conv, "keep the API decisions"); err != nil || !again.Duplicate {
		t.Fatalf("retry %+v err=%v", again, err)
	}
	// The idle conversation compacts without a new input.
	deadline := time.Now().Add(10 * time.Second)
	for {
		state, err = d.client.Context(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		if !state.Pending || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cli = cliStatus()
	if state.Status != "completed" || state.Pending || state.Status != cli.Status || state.Pending != cli.Pending || state.LastAttempt == nil || state.LastAttempt.FinishedAt == nil || state.FinishedAt == nil {
		t.Fatalf("compacted context %+v cli %+v", state, cli)
	}
	// A completed receipt carries its time; an older one without it shows none.
	completed := time.Date(2026, 11, 26, 13, 1, 0, 0, time.UTC)
	if err = d.host.Store.PutState(ctx, "context:compaction:"+conv, must(json.Marshal(map[string]any{"status": "completed", "attempts": 1, "through": 7, "completedNs": completed.UnixNano()}))); err != nil {
		t.Fatal(err)
	}
	if state, err = d.client.Context(ctx, conv); err != nil || state.LastAttempt == nil || state.LastAttempt.CompletedAt == nil || !state.LastAttempt.CompletedAt.Equal(completed) {
		t.Fatalf("completed attempt %+v err=%v", state.LastAttempt, err)
	}
	if err = d.host.Store.PutState(ctx, "context:compaction:"+conv, json.RawMessage(`{"status":"completed","attempts":1,"through":7}`)); err != nil {
		t.Fatal(err)
	}
	if state, err = d.client.Context(ctx, conv); err != nil || state.LastAttempt == nil || state.LastAttempt.CompletedAt != nil || state.LastAttempt.Attempts != cliStatus().LastAttempt.Attempts {
		t.Fatalf("historical attempt %+v err=%v", state.LastAttempt, err)
	}
	payload := `{"instructions":"` + strings.Repeat("a", localapi.MaxCompactInstructionsBytes+1) + `"}`
	if status, apiErr := post(t, d, `{"request_id":"compact-2","type":"context.compact","conversation_id":"`+conv+`","payload":`+payload+`}`); status != http.StatusBadRequest {
		t.Fatalf("oversized focus status %d %+v", status, apiErr)
	}
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func skillMarkdown(name string) string {
	return "---\nname: " + name + "\ndescription: " + name + " skill\n---\n# " + name + "\n"
}

func TestSkillsRuntimeAndMCPRoutes(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	manager, err := skills.New(skills.Config{AgentHome: d.home})
	if err != nil {
		t.Fatal(err)
	}
	d.host.Engine.Skills = manager
	d.host.Engine.MCP = mcp.New(d.home)
	writeFile(t, filepath.Join(d.home, "skills", "shared-one", "SKILL.md"), skillMarkdown("shared-one"))
	projects, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alpha", "beta"} {
		dir := filepath.Join(projects, name)
		if err := os.MkdirAll(filepath.Join(dir, ".git"), 0o700); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, ".agents", "skills", name+"-skill", "SKILL.md"), skillMarkdown(name+"-skill"))
	}
	writeFile(t, filepath.Join(projects, "alpha", "AGENTS.md"), "# Alpha rules\n")
	alpha := createLocal(t, d, "skills-alpha", filepath.Join(projects, "alpha"))
	beta := createLocal(t, d, "skills-beta", filepath.Join(projects, "beta"))
	names := func(conv string) map[string]string {
		list, err := d.client.Skills(ctx, conv)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, s := range list.Skills {
			out[s.Name] = s.Origin
		}
		return out
	}
	a, b, profile := names(alpha), names(beta), names("")
	if a["alpha-skill"] != skills.OriginProject || a["beta-skill"] != "" || b["beta-skill"] != skills.OriginProject || b["alpha-skill"] != "" {
		t.Fatalf("project skills alpha=%v beta=%v", a, b)
	}
	if a["shared-one"] != skills.OriginShared || b["shared-one"] != skills.OriginShared || len(profile) != 1 || profile["shared-one"] != skills.OriginShared {
		t.Fatalf("shared skills alpha=%v beta=%v profile=%v", a, b, profile)
	}
	file, err := d.client.Skill(ctx, alpha, "alpha-skill")
	if err != nil || file.Content.Text != skillMarkdown("alpha-skill") {
		t.Fatalf("skill file %+v err=%v", file, err)
	}
	if _, err = d.client.Skill(ctx, beta, "alpha-skill"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("other project's skill err=%v", err)
	}

	report, err := d.client.Runtime(ctx, alpha)
	if err != nil || report.Applies != localapi.AppliesWouldLoadNow || report.WorkingDirectory != filepath.Join(projects, "alpha") || len(report.ProjectInstructions) != 1 || !strings.HasSuffix(report.ProjectInstructions[0], "AGENTS.md") {
		t.Fatalf("runtime %+v err=%v", report, err)
	}
	if report, err = d.client.Runtime(ctx, beta); err != nil || len(report.ProjectInstructions) != 0 {
		t.Fatalf("runtime without instructions %+v err=%v", report, err)
	}

	const secret = "Bearer TOP-SECRET-TOKEN-6b"
	writeFile(t, filepath.Join(d.home, "mcp.json"), `{"mcpServers":{
		"remote":{"name":"Remote","transport":"http","url":"http://127.0.0.1:1/mcp","credentialRef":"remote","enabledTools":["*"]},
		"off":{"transport":"http","url":"http://127.0.0.1:1/mcp","disabled":true,"enabledTools":["*"]}}}`)
	writeFile(t, filepath.Join(d.home, "auth", "mcp", "remote.json"), `{"headers":{"Authorization":"`+secret+`"}}`)
	if _, err = d.client.MCPTools(ctx, "remote"); err == nil || strings.Contains(err.Error(), "TOP-SECRET") {
		t.Fatalf("tools of a server that does not answer: %v", err)
	}
	status, body := raw(t, d, http.MethodGet, "/v1/profiles/default/mcp/connections", "")
	if status != http.StatusOK || strings.Contains(string(body), "TOP-SECRET") || strings.Contains(string(body), "credential") && strings.Contains(string(body), "remote.json") {
		t.Fatalf("connections %d %s", status, body)
	}
	var list localapi.MCPConnectionList
	if err = json.Unmarshal(body, &list); err != nil || len(list.Connections) != 2 {
		t.Fatalf("connections %s err=%v", body, err)
	}
	for _, c := range list.Connections {
		if c.ID == "off" && c.Status != "disabled" || c.ID == "remote" && c.Status != "error" {
			t.Fatalf("connection %+v", c)
		}
	}
	if _, err = d.client.MCPTools(ctx, "missing"); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("unknown connection err=%v", err)
	}
}

func TestMCPSwitchRoute(t *testing.T) {
	d := startDaemon(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	d.host.Engine.MCP = mcp.New(d.home)
	defer d.host.Engine.MCP.Close()
	server := sdk.NewServer(&sdk.Implementation{Name: "x", Version: "1"}, nil)
	for _, name := range []string{"a.one", "a.two", "plain"} {
		server.AddTool(&sdk.Tool{Name: name, InputSchema: map[string]any{"type": "object"}, Annotations: &sdk.ToolAnnotations{ReadOnlyHint: true}}, nil)
	}
	web := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil))
	defer web.Close()
	writeFile(t, filepath.Join(d.home, "mcp.json"), `{"mcpServers":{"x":{"transport":"http","url":"`+web.URL+`"}}}`)

	first, err := d.client.MCPTools(ctx, "x")
	if err != nil || len(first.Tools) != 3 || !first.Tools[0].On || first.Tools[0].Group != "a" || first.Tools[0].Effect != "reads" {
		t.Fatalf("tools %+v err=%v", first, err)
	}
	updates := d.client.Subscribe(ctx, "")
	for u := range updates {
		if u.State == localclient.StateConnected {
			break
		}
	}
	change := localapi.MCPSwitch{Connection: "x", Group: "a", Revision: first.Revision}
	if err = d.client.SwitchMCP(ctx, change); err != nil {
		t.Fatal(err)
	}
	for u := range updates {
		if u.Event != nil && u.Event.Kind == localapi.EventSnapshotInvalidate {
			if !strings.Contains(string(u.Event.Payload), `"mcp"`) || u.Event.ConversationID != "" {
				t.Fatalf("event %+v", u.Event)
			}
			break
		}
	}
	after, err := d.client.MCPTools(ctx, "x")
	if err != nil || after.Tools[0].On || after.Tools[0].InputSchema != nil || after.Tools[0].Effect != "reads" || !after.Tools[2].On || after.Tools[2].InputSchema == nil {
		t.Fatalf("tools %+v err=%v", after, err)
	}
	list, err := d.client.MCPConnections(ctx)
	if err != nil || list.Connections[0].ToolCount != 1 {
		t.Fatalf("connections %+v err=%v", list, err)
	}
	if err = d.client.SwitchMCP(ctx, change); apiCode(err) != localapi.CodeConflict {
		t.Fatalf("repeated switch err=%v", err)
	}
	if err = d.client.SwitchMCP(ctx, localapi.MCPSwitch{Connection: "x", Revision: list.Connections[0].Revision}); err != nil {
		t.Fatal(err)
	}
	if list, err = d.client.MCPConnections(ctx); err != nil || list.Connections[0].Status != "disabled" {
		t.Fatalf("connections %+v err=%v", list, err)
	}
	if err = d.client.SwitchMCP(ctx, localapi.MCPSwitch{Connection: "y", Revision: "r"}); apiCode(err) != localapi.CodeNotFound {
		t.Fatalf("unknown connection err=%v", err)
	}
	for _, bad := range []string{`{"connection":"x","on":true}`, `{"connection":"x","revision":"r"}`, `{"connection":"x","on":null,"revision":"r"}`, `{"connection":"x","tool":"a","group":"b","revision":"r"}`, `{"connection":"x","revision":"r","tools":[]}`} {
		if status, body := raw(t, d, http.MethodPost, "/v1/profiles/default/mcp/switch", bad); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", bad, status, body)
		}
	}
}

func TestUsageParsedFromRunEventDetails(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "usage-1", "")
	run, err := d.host.Store.StartRun(ctx, conv, "hello")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UnixNano()
	for i, e := range []struct{ kind, status, detail string }{
		{"model", "ok", "codex/gpt-5.5 in=1200 out=80"},
		{"tool", "ok", "python_repl"},
		{"model", "ok", "anthropic/claude-opus-5-5 in=300 out=40 cache_read=9000 cache_write=500"},
		{"model", "error", "codex/gpt-5.5"},
		{"model", "ok", "anthropic/claude-opus-5-5 in=20 out=10 cache_read=9400 cache_write=0"},
	} {
		if err = d.host.Store.RecordRunEvent(ctx, store.RunEvent{RunID: run, ConversationID: conv, Kind: e.kind, Status: e.status, StartedNS: now + int64(i), FinishedNS: now + int64(i) + 1, Detail: e.detail}); err != nil {
			t.Fatal(err)
		}
	}
	if err = d.host.Store.FinishRun(ctx, run, "completed", nil); err != nil {
		t.Fatal(err)
	}
	events, err := d.client.RunEvents(ctx, conv, run)
	if err != nil || len(events.Events) != 5 {
		t.Fatalf("events %+v err=%v", events, err)
	}
	first, tool, cached, failed := events.Events[0].Usage, events.Events[1].Usage, events.Events[2].Usage, events.Events[3].Usage
	if first == nil || first.Input != 1200 || first.Output != 80 || first.CacheRead != nil || first.CacheWrite != nil || tool != nil || failed != nil {
		t.Fatalf("usage first=%+v tool=%+v failed=%+v", first, tool, failed)
	}
	if cached == nil || cached.CacheRead == nil || *cached.CacheRead != 9000 || *cached.CacheWrite != 500 {
		t.Fatalf("cached usage %+v", cached)
	}
	_, body := raw(t, d, http.MethodGet, "/v1/profiles/default/conversations/"+conv+"/timings/"+run+"/events", "")
	var rawEvents struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if err = json.Unmarshal(body, &rawEvents); err != nil {
		t.Fatal(err)
	}
	var firstUsage map[string]json.RawMessage
	if err = json.Unmarshal(rawEvents.Events[0]["usage"], &firstUsage); err != nil || firstUsage["cache_read"] != nil || firstUsage["input"] == nil {
		t.Fatalf("event without cache fields: %s err=%v", rawEvents.Events[0]["usage"], err)
	}
	timings, err := d.client.Timings(ctx, conv, 10)
	if err != nil || len(timings.Runs) != 1 {
		t.Fatalf("timings %+v err=%v", timings, err)
	}
	u := timings.Runs[0].Usage
	if u.Input != 1200+300+20 || u.Output != 80+40+10 || u.ReportedCalls != 3 || u.CacheReportedCalls != 2 || u.CacheRead == nil || *u.CacheRead != 9000+9400 || *u.CacheWrite != 500 {
		t.Fatalf("run usage %+v", u)
	}
}

func TestParseUsageRejectsOtherShapes(t *testing.T) {
	for _, detail := range []string{"", "codex/gpt", "codex/gpt in=1", "codex/gpt in=x out=2", "codex/gpt in=1 out=2 extra=3", "codex/gpt in=1 in=2 out=3"} {
		if u := parseUsage("model", detail); u != nil {
			t.Fatalf("%q parsed as %+v", detail, u)
		}
	}
	if parseUsage("tool", "x in=1 out=2") != nil {
		t.Fatal("tool event parsed")
	}
}
