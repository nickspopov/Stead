package apiserver

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/store"
)

// engineError maps a subsystem the daemon was composed without, and safe MCP
// diagnostics, to contract codes.
func engineError(err error) error {
	var mcpErr *mcp.Error
	switch {
	case errors.Is(err, engine.ErrUnavailable):
		return apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, "not available in this daemon")
	case errors.As(err, &mcpErr) && mcpErr.Kind == "KeyError":
		return notFound("MCP connection")
	case errors.As(err, &mcpErr) && mcpErr.Kind == "McpConflict":
		return apiError(http.StatusConflict, localapi.CodeConflict, mcpErr.Message)
	case errors.As(err, &mcpErr):
		return apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, mcpErr.Error())
	}
	return err
}

func (s *server) runtime(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	info, err := s.Engine.RuntimeReport(ctx, id)
	if err != nil {
		return engineError(err)
	}
	report := localapi.RuntimeReport{ConversationID: id, Applies: localapi.AppliesWouldLoadNow, Product: info.Product, Provider: info.Provider, Model: info.Model, Thinking: info.Thinking,
		OS: info.OS, Architecture: info.Architecture, WorkingDirectory: info.WorkingDirectory, Python: info.Python, Execution: info.Execution, ArtifactDirectory: info.ArtifactDirectory,
		ProjectInstructions: []string{}}
	report.ProjectInstructions = append(report.ProjectInstructions, info.ProjectInstructions...)
	return writeJSON(w, http.StatusOK, report)
}

// skillScope validates the optional conversation_id query.
func (s *server) skillScope(ctx context.Context, r *http.Request) (string, error) {
	id := r.URL.Query().Get("conversation_id")
	if id != "" {
		if _, err := s.conversationView(ctx, id); err != nil {
			return "", err
		}
	}
	return id, nil
}

func (s *server) skills(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := s.skillScope(ctx, r)
	if err != nil {
		return err
	}
	catalog, err := s.Engine.SkillCatalog(ctx, id)
	if err != nil {
		return engineError(err)
	}
	list := localapi.SkillList{ConversationID: id, Skills: []localapi.SkillInfo{}, Warnings: []localapi.SkillWarning{}}
	for _, skill := range catalog.Skills {
		list.Skills = append(list.Skills, localapi.SkillInfo{Name: skill.Name, Description: skill.Description, Origin: skill.Origin, Type: skill.Type, Path: skill.Path,
			DisableModelInvocation: skill.DisableModelInvocation, PythonImport: skill.PythonImport})
	}
	for _, warning := range catalog.Warnings {
		list.Warnings = append(list.Warnings, localapi.SkillWarning{Path: warning.Path, Code: warning.Code, Message: warning.Message})
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) skill(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := s.skillScope(ctx, r)
	if err != nil {
		return err
	}
	name := r.PathValue("name")
	catalog, err := s.Engine.SkillCatalog(ctx, id)
	if err != nil {
		return engineError(err)
	}
	found := false
	for _, skill := range catalog.Skills {
		found = found || skill.Name == name
	}
	if !found {
		return notFound("skill")
	}
	content, err := s.Engine.ReadSkill(ctx, id, name)
	if err != nil {
		return engineError(err)
	}
	return writeJSON(w, http.StatusOK, localapi.SkillFile{Name: name, Content: bounded(content, len(content), localapi.MaxSkillBytes)})
}

func (s *server) nativeTools(w http.ResponseWriter, r *http.Request) error {
	if s.Engine.OfferedTools == nil {
		return engineError(engine.ErrUnavailable)
	}
	names, err := s.Engine.OfferedTools(r.Context())
	if err != nil {
		return err
	}
	list := localapi.NativeToolList{Tools: []localapi.NativeTool{}}
	for _, name := range names {
		list.Tools = append(list.Tools, localapi.NativeTool{Name: name})
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) nativeConnectors(w http.ResponseWriter, r *http.Request) error {
	if s.Engine.OfferedConnectors == nil {
		return engineError(engine.ErrUnavailable)
	}
	connectors, err := s.Engine.OfferedConnectors(r.Context())
	if err != nil {
		return err
	}
	list := localapi.NativeToolList{Tools: []localapi.NativeTool{}}
	for _, c := range connectors {
		list.Tools = append(list.Tools, localapi.NativeTool{Name: c.Name, SignIn: c.SignIn, Unavailable: c.Unavailable})
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) mcpConnections(w http.ResponseWriter, r *http.Request) error {
	connections, err := s.Engine.MCPConnections(r.Context())
	if err != nil {
		return engineError(err)
	}
	list := localapi.MCPConnectionList{Connections: []localapi.MCPConnection{}}
	for _, c := range connections {
		item := localapi.MCPConnection{ID: c.ConnectionID, Name: c.Name, Status: c.Status, VerifiedAt: c.VerifiedAt, ToolCount: c.ToolCount, Revision: c.Revision}
		if c.Error != nil {
			item.Error = &localapi.MCPError{Kind: c.Error.Kind, Message: c.Error.Message}
		}
		list.Connections = append(list.Connections, item)
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) mcpTools(w http.ResponseWriter, r *http.Request) error {
	connection := r.PathValue("connection")
	inventory, err := s.Engine.MCPTools(r.Context(), connection)
	if err != nil {
		return engineError(err)
	}
	list := localapi.MCPToolList{ConnectionID: connection, Tools: []localapi.MCPTool{}, Revision: inventory.Revision}
	for _, t := range inventory.Tools {
		tool := localapi.MCPTool{Name: t.Name, Description: t.Description, Group: t.Group, Effect: t.Effect, On: t.On, New: t.New}
		if t.On {
			tool.InputSchema, tool.OutputSchema, tool.Annotations = t.InputSchema, t.OutputSchema, t.Annotations
		}
		list.Tools = append(list.Tools, tool)
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) mcpSwitch(w http.ResponseWriter, r *http.Request) error {
	var p struct {
		localapi.MCPSwitch
		On *bool `json:"on"` // a missing one is not "off"
	}
	if err := decodeStrict(r.Body, &p); err != nil {
		return err
	}
	if p.On == nil || p.Connection == "" || p.Revision == "" || p.Tool != "" && p.Group != "" {
		return invalid("name a connection, its revision, on or off, and at most one of tool and group")
	}
	if err := s.Engine.SwitchMCP(mcp.Switch{Connection: p.Connection, Tool: p.Tool, Group: p.Group, On: *p.On, Revision: p.Revision}); err != nil {
		return engineError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}

// contextState combines context.inspect with the compaction status that
// `stead context status` prints.
func (s *server) contextState(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	inspection, err := s.Engine.ContextInspection(ctx, id)
	if err != nil {
		return engineError(err)
	}
	status, err := s.Engine.CompactionStatus(ctx, id)
	if err != nil {
		return err
	}
	current, budget := inspection.Current, inspection.Current.Budget
	out := localapi.ContextState{ConversationID: id, Pending: status.Pending, Status: status.Status, FinishedAt: nsTime(status.FinishedNS),
		Budget: localapi.ContextBudget{ContextTokens: budget.ContextTokens, ReservedOutputTokens: budget.ReservedOutputTokens, SafetyTokens: budget.SafetyTokens, InputLimit: budget.InputLimit,
			EstimatedInputTokens: budget.EstimatedInputTokens, EstimateBasis: budget.EstimateBasis, ImageTokensPerImage: budget.ImageTokens, ImageBytes: budget.ImageBytes, ImageBytesLimit: budget.ImageBytesLimit, Unbounded: budget.Unbounded},
		CurrentManifest: localapi.ContextManifest{MemorySHA: current.MemorySHA, PromptVersion: current.PromptVersion, HistoryCount: len(current.HistoryIDs), SummaryThrough: current.SummaryThrough, FoldCount: len(current.Folds)}}
	if a := status.LastAttempt; a != nil {
		out.LastAttempt = &localapi.CompactionAttempt{Status: a.Status, Kind: a.Kind, Attempts: a.Attempts, Through: a.Through, CompletedAt: nsTime(a.CompletedNS), FinishedAt: nsTime(a.FinishedNS), Error: a.Error}
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) compact(ctx context.Context, requestID, conversation string, p localapi.CompactPayload) (localapi.Receipt, error) {
	return receipt(s.Host.RequestCompaction(ctx, host.CompactRequest{RequestID: requestID, ConversationID: conversation, Instructions: p.Instructions}))
}

// parseUsage reads the engine's own model event detail
// "provider/model in=N out=N [cache_read=N cache_write=N]" (engine.go). Any
// other shape, including failed calls without counters, is not reported.
func parseUsage(kind, detail string) *localapi.Usage {
	fields := strings.Fields(detail)
	if kind != "model" || len(fields) < 3 {
		return nil
	}
	var u localapi.Usage
	seen := map[string]bool{}
	for _, field := range fields[1:] {
		key, raw, ok := strings.Cut(field, "=")
		n, err := strconv.Atoi(raw)
		if !ok || err != nil || n < 0 || seen[key] {
			return nil
		}
		seen[key] = true
		switch key {
		case "in":
			u.Input = n
		case "out":
			u.Output = n
		case "cache_read":
			u.CacheRead = &n
		case "cache_write":
			u.CacheWrite = &n
		default:
			return nil
		}
	}
	if !seen["in"] || !seen["out"] {
		return nil
	}
	return &u
}

// runUsage sums the reported usage of one run's model events.
func runUsage(events []store.RunEvent) localapi.RunUsage {
	var sum localapi.RunUsage
	add := func(total **int, n *int) {
		if n == nil {
			return
		}
		if *total == nil {
			*total = new(int)
		}
		**total += *n
	}
	for _, e := range events {
		u := parseUsage(e.Kind, e.Detail)
		if u == nil {
			continue
		}
		sum.ReportedCalls++
		sum.Input += u.Input
		sum.Output += u.Output
		if u.CacheRead != nil || u.CacheWrite != nil {
			sum.CacheReportedCalls++
		}
		add(&sum.CacheRead, u.CacheRead)
		add(&sum.CacheWrite, u.CacheWrite)
	}
	return sum
}
