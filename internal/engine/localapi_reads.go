package engine

import (
	"context"
	"errors"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/skills"
)

// Exported reads for the local API. They compute what a run started now would
// use; none of them invokes a model.

// ErrUnavailable reports that the engine was composed without the subsystem.
var ErrUnavailable = errors.New("engine: subsystem unavailable")

// RuntimeReport is runtime.info for the conversation.
func (e *Engine) RuntimeReport(ctx context.Context, id string) (RuntimeInfo, error) {
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return RuntimeInfo{}, err
	}
	return runtimeReport(ctx, config), nil
}

// skillManager is the profile collection for id "", else the conversation's
// view including its project skills.
func (e *Engine) skillManager(ctx context.Context, id string) (*skills.Manager, error) {
	if e.Skills == nil {
		return nil, ErrUnavailable
	}
	if id == "" {
		return e.Skills, nil
	}
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	return e.projectSkills(config), nil
}

// SkillCatalog is the owner catalog, including skills disabled for the model.
func (e *Engine) SkillCatalog(ctx context.Context, id string) (skills.Catalog, error) {
	manager, err := e.skillManager(ctx, id)
	if err != nil {
		return skills.Catalog{}, err
	}
	return manager.Discover()
}

// ReadSkill returns SKILL.md for an owner read, disabled skills included.
func (e *Engine) ReadSkill(ctx context.Context, id, name string) (string, error) {
	manager, err := e.skillManager(ctx, id)
	if err != nil {
		return "", err
	}
	return manager.Read(name)
}

// MCPConnections lists configured connections; credentials are never part of a
// row. It says what is known and contacts no server.
func (e *Engine) MCPConnections(ctx context.Context) ([]mcp.Connection, error) {
	if e.MCP == nil {
		return nil, ErrUnavailable
	}
	return e.MCP.ListConnections(ctx, false)
}

// MCPTools lists all tools of one connection, also those that are off; it contacts the server.
func (e *Engine) MCPTools(ctx context.Context, connection string) (mcp.Inventory, error) {
	if e.MCP == nil {
		return mcp.Inventory{}, ErrUnavailable
	}
	return e.MCP.OwnerTools(ctx, connection)
}

// SwitchMCP is the owner's choice for a server, a group of tools or a tool.
func (e *Engine) SwitchMCP(w mcp.Switch) error {
	if e.MCP == nil {
		return ErrUnavailable
	}
	if err := e.MCP.Switch(w); err != nil {
		return err
	}
	e.observe(Event{Kind: EventSnapshotInvalidate, Sections: []string{"mcp"}})
	return nil
}

// ContextInspection is context.inspect: the projection a model request built
// now would use, without compacting.
func (e *Engine) ContextInspection(ctx context.Context, id string) (contextmanager.Inspection, error) {
	if e.Context == nil {
		return contextmanager.Inspection{}, ErrUnavailable
	}
	// Resident inspection reports the accepted layout, never a speculative
	// ordinary projection. In particular Off must not rebuild context.
	if resident, err := e.Store.IsResident(ctx, id); err != nil {
		return contextmanager.Inspection{}, err
	} else if resident {
		last, err := e.Context.LastManifest(ctx, id)
		last.Budget = last.InspectionBudget()
		return contextmanager.Inspection{Current: last, LastManifest: last}, err
	}
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return contextmanager.Inspection{}, err
	}
	requestCtx := ctx
	if e.Skills != nil {
		catalog, err := e.projectSkills(config).Discover()
		if err != nil {
			return contextmanager.Inspection{}, err
		}
		requestCtx = context.WithValue(ctx, skillCatalogKey{}, catalog)
	}
	system, err := e.basePrompt(requestCtx, id, config)
	if err != nil {
		return contextmanager.Inspection{}, err
	}
	return e.Context.Inspect(ctx, id, system)
}

// RequestCompaction is context.compact: it records intent only; compaction
// runs at the next model request or through CompactPending.
func (e *Engine) RequestCompaction(ctx context.Context, id, instructions string) (CompactionStatus, error) {
	if e.Context == nil {
		return CompactionStatus{}, ErrUnavailable
	}
	return e.requestCompaction(ctx, id, instructions)
}
