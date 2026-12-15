package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

// This is a local state fixture, NOT a sandbox or real multi-install Slack test.
// Both homes stay open; the same skill/plugin/credential/Slack event identifiers
// deliberately collide. No provider process, Python kernel or Slack socket runs.
func TestCombinedTwoHomeProfileIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	a := newProfileFixture(t, ctx, "A", "B")
	b := newProfileFixture(t, ctx, "B", "A")
	profiles := []*profileFixture{a, b}

	t.Run("memory-history-skills-and-compaction", func(t *testing.T) {
		for _, p := range profiles {
			var history []store.Message
			for i := 0; i < 8; i++ {
				response := "synthetic completed response"
				if i == 0 {
					// Older than the verbatim tail the default budget keeps.
					response = strings.Repeat(response+" ", 1200)
				}
				history = append(history,
					store.Message{Role: "user", Text: fmt.Sprintf("%s %d", profileMarker(p.tag, "HISTORY"), i)},
					store.Message{Role: "assistant", Text: response})
			}
			_, err := p.engine.Store.AppendBatch(ctx, p.route.Conversation, history)
			profileOK(t, err)
			text, err := p.engine.Respond(ctx, p.route.Conversation, "initial local request")
			profileOK(t, err)
			if text != profileMarker(p.tag, "ANSWER") {
				t.Fatal("wrong provider result")
			}
			catalog, err := p.engine.Skills.Discover()
			profileOK(t, err)
			if len(catalog.Skills) != 1 || len(catalog.Warnings) != 0 || catalog.Skills[0].Description != profileMarker(p.tag, "SKILL") {
				t.Fatal("skill inventory crossed homes")
			}
			body, err := p.engine.Skills.Read("profile-skill")
			profileOK(t, err)
			if !strings.Contains(body, profileMarker(p.tag, "SKILL_BODY")) || strings.Contains(body, profileMarker(p.other, "SKILL_BODY")) {
				t.Fatal("same-named skill read crossed homes")
			}
			before, err := p.engine.Store.Messages(ctx, p.route.Conversation)
			profileOK(t, err)
			compacted, err := p.engine.Context.Compact(ctx, p.route.Conversation, "synthetic base")
			profileOK(t, err)
			after, err := p.engine.Store.Messages(ctx, p.route.Conversation)
			profileOK(t, err)
			if !reflect.DeepEqual(before, after) || compacted.Manifest.SummaryThrough == 0 || p.provider.summaries != 1 {
				t.Fatal("compaction did not preserve canonical history and create one projection")
			}
			if !strings.Contains(compacted.System, profileMarker(p.tag, "ROOT")) || !strings.Contains(compacted.System, profileMarker(p.tag, "SUMMARY")) || strings.Contains(compacted.System, "PROFILE_"+p.other+"_") {
				t.Fatal("root/summary projection crossed homes")
			}
			_, err = p.engine.Respond(ctx, p.route.Conversation, "request after compaction")
			profileOK(t, err)
			if !strings.Contains(p.provider.last.System, profileMarker(p.tag, "SUMMARY")) {
				t.Fatal("ordinary inference did not retain its own summary")
			}
			deferred, err := p.engine.Memory.Read(ctx, "deferred/only-"+p.tag+".md")
			profileOK(t, err)
			if deferred != profileMarker(p.tag, "DEFERRED") {
				t.Fatal("wrong deferred memory")
			}
			if _, err = p.engine.Memory.Read(ctx, "deferred/only-"+p.other+".md"); err == nil {
				t.Fatal("foreign deferred file appeared in memory API")
			}
		}
		// A new committed root activates in A without advancing B's snapshot.
		beforeB, err := b.engine.Memory.Snapshot(ctx)
		profileOK(t, err)
		profileOK(t, a.engine.Memory.Write(ctx, "persona.md", profileMarker("A", "ROOT")+"_v2", "synthetic A update"))
		for _, p := range profiles {
			_, err = p.engine.Respond(ctx, p.route.Conversation, "request after A-only update")
			profileOK(t, err)
		}
		if !strings.Contains(a.provider.last.System, profileMarker("A", "ROOT")+"_v2") {
			t.Fatal("A used stale root")
		}
		afterB, err := b.engine.Memory.Snapshot(ctx)
		profileOK(t, err)
		if beforeB.Revision != afterB.Revision || beforeB.Text != afterB.Text {
			t.Fatal("A commit changed B memory")
		}
		if _, err = a.engine.Store.Messages(ctx, b.route.Conversation); err == nil {
			t.Fatal("A read B conversation")
		}
		if _, err = b.engine.Respond(ctx, a.route.Conversation, "foreign conversation"); err == nil {
			t.Fatal("B admitted A conversation")
		}
	})

	t.Run("mcp-config-and-same-reference-credentials", func(t *testing.T) {
		// Only A has a credential. B must not fall back to A's same-named ref.
		profileOK(t, a.engine.MCP.SaveCredential("shared-ref", profileCredential("A")))
		_, err := b.engine.MCP.ListTools(ctx, "fixture")
		var mcpErr *mcp.Error
		if !errors.As(err, &mcpErr) || mcpErr.Kind != "McpCredentialsUnavailable" || b.httpCalls.Load() != 0 {
			t.Fatal("missing B credential did not fail locally")
		}
		profileOK(t, b.engine.MCP.SaveCredential("shared-ref", profileCredential("B")))
		for _, p := range profiles {
			tools, err := p.engine.MCP.ListTools(ctx, "fixture")
			profileOK(t, err)
			if len(tools) != 1 || tools[0].Description != profileMarker(p.tag, "MCP") {
				t.Fatal("MCP inventory crossed homes")
			}
			result, err := p.engine.MCP.CallTool(ctx, "fixture", "whoami", map[string]any{})
			profileOK(t, err)
			data, err := json.Marshal(result)
			profileOK(t, err)
			if !strings.Contains(string(data), profileMarker(p.tag, "MCP_RESULT")) || strings.Contains(string(data), "PROFILE_"+p.other+"_") {
				t.Fatal("MCP call reached foreign endpoint")
			}
			info, err := os.Stat(filepath.Join(p.home, "auth", "mcp", "shared-ref.json"))
			profileOK(t, err)
			if info.Mode().Perm() != 0600 || p.badAuth.Load() != 0 || p.httpCalls.Load() == 0 {
				t.Fatal("MCP credential scope/permissions failed")
			}
		}
	})

	t.Run("slack-alias-dedup-outbox-artifacts-and-reopen", func(t *testing.T) {
		// Same owner/workspace/channel/event in both homes is intentional: this
		// proves local ledger scope, NOT protection from duplicate installations.
		e := event("same-event", "100.1", "", "synthetic inbound")
		for _, p := range profiles {
			accepted, err := p.slack.ledger.accept(ctx, e, residentState{})
			profileOK(t, err)
			if !accepted {
				t.Fatal("other home's receipt suppressed new event")
			}
			accepted, err = p.slack.ledger.accept(ctx, e, residentState{})
			profileOK(t, err)
			if accepted {
				t.Fatal("local duplicate accepted")
			}
			q, err := p.slack.ledger.next(ctx, false)
			profileOK(t, err)
			claimed, err := p.slack.ledger.claim(ctx, q, p.route)
			profileOK(t, err)
			if !claimed {
				t.Fatal("local inbox not claimed")
			}
			profileOK(t, p.slack.ledger.finish(ctx, q, profileMarker(p.tag, "OUTBOX"), true))
			got, err := p.slack.ledger.byAlias(ctx, aliasKey(e))
			profileOK(t, err)
			if got.Conversation != p.route.Conversation {
				t.Fatal("alias crossed homes")
			}
			foreign := a
			if p == a {
				foreign = b
			}
			if _, err = p.slack.ledger.byID(ctx, foreign.route.ID); !errors.Is(err, sql.ErrNoRows) {
				t.Fatal("foreign route resolved")
			}
			file := filepath.Join(p.slack.ArtifactDir(), "same-name.txt")
			profileWrite(t, file, profileMarker(p.tag, "ARTIFACT"))
			profileOK(t, p.slack.SendFile(ctx, p.route.ID, file, "synthetic queued file"))
			foreignFile := filepath.Join(foreign.slack.ArtifactDir(), "same-name.txt")
			if err = p.slack.SendFile(ctx, p.route.ID, foreignFile, "must fail"); err == nil {
				t.Fatal("foreign artifact queued")
			}
			if countState(t, p.slack.ledger, "outbox", "pending") != 2 {
				t.Fatal("wrong local outbox count")
			}
		}
		if a.slack.ledger.inputID(1) == b.slack.ledger.inputID(1) {
			t.Fatal("input identities not ledger-namespaced")
		}
		d, err := a.slack.ledger.outgoing(ctx)
		profileOK(t, err)
		if d.Text != profileMarker("A", "OUTBOX") {
			t.Fatal("wrong A outbox")
		}
		// Simulated ledger transition only; nothing is sent to Slack.
		profileOK(t, a.slack.ledger.delivered(ctx, d.ID, "accepted", "synthetic-ts", "", 0))
		if countState(t, b.slack.ledger, "outbox", "pending") != 2 {
			t.Fatal("A delivery transition changed B")
		}
		id := a.slack.ledger.id
		profileOK(t, a.slack.Close())
		a.slack, err = New(a.slackConfig, a.engine)
		profileOK(t, err)
		got, err := a.slack.ledger.byAlias(ctx, aliasKey(e))
		profileOK(t, err)
		if a.slack.ledger.id != id || got != a.route || countState(t, a.slack.ledger, "outbox", "pending") != 1 {
			t.Fatal("A ledger state did not survive reopen")
		}
		accepted, err := a.slack.ledger.accept(ctx, e, residentState{})
		profileOK(t, err)
		if accepted {
			t.Fatal("receipt lost on reopen")
		}
		got, err = b.slack.ledger.byAlias(ctx, aliasKey(e))
		profileOK(t, err)
		if got != b.route {
			t.Fatal("A reopen changed B route")
		}
	})
}

type profileFixture struct {
	home, tag, other   string
	engine             *engine.Engine
	provider           *profileProvider
	slack              *Service
	slackConfig        Config
	route              route
	httpCalls, badAuth atomic.Int32
}

type profileProvider struct {
	tag, other string
	summaries  int
	last       provider.Request
}

func (p *profileProvider) Complete(_ context.Context, r provider.Request) (provider.Result, error) {
	raw, err := json.Marshal(r)
	if err != nil {
		return provider.Result{}, err
	}
	if strings.Contains(string(raw), "PROFILE_"+p.other+"_") {
		return provider.Result{}, errors.New("foreign profile entered provider request")
	}
	if r.ToolsDisabled {
		p.summaries++
		if r.Purpose != "summary" || len(r.Messages) != 1 || !strings.Contains(r.Messages[0].Text, profileMarker(p.tag, "HISTORY")) || strings.Contains(string(raw), profileMarker(p.tag, "ROOT")) {
			return provider.Result{}, errors.New("summary scope is not the local transcript-only scope")
		}
		return provider.Result{Text: profileMarker(p.tag, "SUMMARY")}, nil
	}
	if !strings.Contains(r.System, profileMarker(p.tag, "ROOT")) || !strings.Contains(r.System, profileMarker(p.tag, "SKILL")) {
		return provider.Result{}, errors.New("ordinary inference omitted local root/skill catalog")
	}
	p.last = r
	return provider.Result{Text: profileMarker(p.tag, "ANSWER")}, nil
}

func newProfileFixture(t *testing.T, ctx context.Context, tag, other string) *profileFixture {
	t.Helper()
	p := &profileFixture{home: t.TempDir(), tag: tag, other: other}
	mem, err := memory.Open(filepath.Join(p.home, "memory"))
	profileOK(t, err)
	profileOK(t, mem.Init(ctx))
	profileOK(t, mem.Write(ctx, "persona.md", profileMarker(tag, "ROOT"), "synthetic profile root"))
	profileOK(t, mem.Write(ctx, "deferred/only-"+tag+".md", profileMarker(tag, "DEFERRED"), "synthetic deferred fact"))
	sk, err := skills.New(skills.Config{AgentHome: p.home})
	profileOK(t, err)
	profileWrite(t, filepath.Join(p.home, "skills", "profile-skill", "SKILL.md"), "---\nname: profile-skill\ndescription: "+profileMarker(tag, "SKILL")+"\n---\n"+profileMarker(tag, "SKILL_BODY"))
	db, err := store.Open(filepath.Join(p.home, "state.sqlite"))
	profileOK(t, err)
	t.Cleanup(func() { profileOK(t, db.Close()) })
	p.provider = &profileProvider{tag: tag, other: other}
	p.engine = &engine.Engine{Store: db, Memory: mem, Skills: sk, MCP: mcp.New(p.home), Provider: p.provider,
		Config: engine.Config{Provider: "fixture", Model: "fixture", System: "Synthetic profile test only", WorkingDirectory: p.home}}
	t.Cleanup(func() { profileOK(t, p.engine.Close()) })
	profileOK(t, p.engine.ConfigureContext())

	server := sdk.NewServer(&sdk.Implementation{Name: "profile-fixture", Version: "1"}, nil)
	server.AddTool(&sdk.Tool{Name: "whoami", Description: profileMarker(tag, "MCP"), InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
			return &sdk.CallToolResult{StructuredContent: map[string]any{"profile": profileMarker(tag, "MCP_RESULT")}}, nil
		})
	handler := sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return server }, nil)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.httpCalls.Add(1)
		if r.Header.Get("Authorization") != profileCredential(tag).Headers["Authorization"] {
			p.badAuth.Add(1)
			http.Error(w, "fixture authorization mismatch", http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(endpoint.Close)
	t.Cleanup(func() { profileOK(t, p.engine.MCP.Close()) })
	config, err := json.Marshal(mcp.Config{MCPServers: map[string]mcp.ServerConfig{"fixture": {
		Transport: "http", URL: endpoint.URL, CredentialRef: "shared-ref", CallTimeoutMs: 2000,
	}}})
	profileOK(t, err)
	profileWrite(t, filepath.Join(p.home, "mcp.json"), string(config))
	p.slackConfig = Config{BotToken: "synthetic-bot", AppToken: "synthetic-app", OwnerUserID: "UOWNER", WorkspaceID: "TOWNER", DBPath: filepath.Join(p.home, "slack.sqlite"), APIURL: "http://127.0.0.1:1/"}
	p.slack, err = New(p.slackConfig, p.engine)
	profileOK(t, err)
	t.Cleanup(func() { profileOK(t, p.slack.Close()) })
	p.engine.Config.ArtifactDirectory = p.slack.ArtifactDir()
	p.route, err = p.slack.resolve(ctx, event("route-event", "100.1", "", "synthetic route"))
	profileOK(t, err)
	return p
}

func profileMarker(tag, kind string) string { return "PROFILE_" + tag + "_" + kind + "_SENTINEL" }
func profileCredential(tag string) mcp.Credential {
	return mcp.Credential{Headers: map[string]string{"Authorization": "Bearer synthetic-" + tag + "-credential"}}
}
func profileOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func profileWrite(t *testing.T, path, text string) {
	t.Helper()
	profileOK(t, os.MkdirAll(filepath.Dir(path), 0700))
	profileOK(t, os.WriteFile(path, []byte(text), 0600))
}
