package engine

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nickspopov/stead/internal/skills"
)

// projectSkills adds the conversation's Git work tree collection
// (<top level>/.agents/skills). An empty WorkingDirectory means no project.
func (e *Engine) projectSkills(config Config) *skills.Manager {
	return e.Skills.ForProject(skills.ProjectRoot(config.WorkingDirectory))
}

func (e *Engine) skillCapability(ctx context.Context, id, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.Skills == nil {
		return nil, errors.New("skills unavailable")
	}
	config, err := e.modelConfig(ctx, id)
	if err != nil {
		return nil, err
	}
	manager := e.projectSkills(config)
	var a struct {
		Name        string `json:"name"`
		Content     string `json:"content"`
		Description string `json:"description"`
		Python      bool   `json:"python"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	var value any
	switch method {
	case "skills.list":
		catalog, loadErr := manager.Discover()
		if loadErr != nil {
			return nil, loadErr
		}
		value = catalog.ModelCatalog()
	case "skills.read":
		value, err = manager.ReadModel(a.Name)
	case "skills.create":
		value, err = e.Skills.Create(a.Name, a.Content)
	case "skills.update":
		value, err = e.Skills.Update(a.Name, a.Content)
	case "skills.delete":
		err = e.Skills.Delete(a.Name)
		value = "deleted"
	case "skills.scaffold":
		value, err = e.Skills.Scaffold(a.Name, a.Description, a.Python)
	case "skills.python_modules":
		catalog, loadErr := manager.Discover()
		if loadErr != nil {
			return nil, loadErr
		}
		value = catalog.PythonModules()
	default:
		return nil, errors.New("unknown skill operation")
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
func init() {
	registerCapabilities(
		Capability{"skills.list", "Discover configured markdown/Python skills, metadata and warnings; does not execute or install.", map[string]string{}},
		Capability{"skills.read", "Load full SKILL.md instructions on demand.", map[string]string{"name": "skill name"}},
		Capability{"skills.create", "Create agent-shared skill instructions; no code execution.", map[string]string{"name": "skill name", "content": "SKILL.md frontmatter and body"}},
		Capability{"skills.update", "Update managed skill instructions.", map[string]string{"name": "skill name", "content": "SKILL.md frontmatter and body"}},
		Capability{"skills.delete", "Delete managed shared skill.", map[string]string{"name": "skill name"}},
		Capability{"skills.scaffold", "Scaffold markdown or Python-backed skill for explicit development.", map[string]string{"name": "skill name", "description": "routing description", "python": "bool"}},
		Capability{"skills.python_modules", "Inspect Python skill import manifests; no automatic dependency installation.", map[string]string{}},
	)
}
