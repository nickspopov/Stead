package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/skills"
)

type skillCatalogKey struct{}

func (e *Engine) basePrompt(ctx context.Context, id string, config Config) (string, error) {
	system := config.System
	if e.Tasks != nil {
		_, child, err := e.Tasks.Parent(ctx, id)
		if err != nil {
			return "", err
		}
		if child {
			system = config.ChildSystem
		}
	}
	if config.MemoryPrompt != "" {
		none, err := e.memoryNone(ctx, id)
		if err != nil {
			return "", err
		}
		if none {
			system = strings.Replace(system, "\n\n"+config.MemoryPrompt, "", 1)
		}
	}
	system += "\n\n" + runtimePrompt(config) + pinnedProjectInstructions(ctx, config.WorkingDirectory).prompt
	if e.Skills != nil {
		catalog, pinned := ctx.Value(skillCatalogKey{}).(skills.Catalog)
		if !pinned {
			var err error
			catalog, err = e.projectSkills(config).Discover()
			if err != nil {
				return "", fmt.Errorf("skill discovery: %w", err)
			}
		}
		system += "\n\n" + catalog.Prompt()
	}
	if e.Harness != nil {
		snapshot, err := e.Harness.PromptSnapshot(ctx, id)
		if err != nil {
			return "", err
		}
		if snapshot.Text != "" {
			system += "\n\nScoped operational instructions (revision " + snapshot.Revision + "):\n" + snapshot.Text
		}
	}
	return system, nil
}
