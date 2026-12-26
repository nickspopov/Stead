package engine

import (
	"context"
	"fmt"
	"strings"

	"github.com/nickspopov/stead/internal/harness"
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
	owner, pinned, err := e.ownerInstructionsSection(ctx)
	if err != nil {
		return "", err
	}
	if owner != "" && !pinned {
		_, reflector, err := e.reflectorRun(ctx, id)
		if err != nil {
			return "", err
		}
		if reflector {
			owner = ""
		}
	}
	system += owner
	system += "\n\n" + runtimePrompt(config) + pinnedProjectInstructions(ctx, config.WorkingDirectory).prompt
	catalog, err := e.skillsPrompt(ctx, config)
	if err != nil {
		return "", err
	}
	system += catalog
	scoped, err := e.scopedInstructions(ctx, id)
	if err != nil {
		return "", err
	}
	if scoped != "" {
		system += "\n\n" + scoped
	}
	return system, nil
}

// skillsPrompt is the run's skill catalog section, empty without skills.
func (e *Engine) skillsPrompt(ctx context.Context, config Config) (string, error) {
	if e.Skills == nil {
		return "", nil
	}
	catalog, pinned := ctx.Value(skillCatalogKey{}).(skills.Catalog)
	if !pinned {
		var err error
		catalog, err = e.projectSkills(config).Discover()
		if err != nil {
			return "", fmt.Errorf("skill discovery: %w", err)
		}
	}
	return "\n\n" + catalog.Prompt(), nil
}

// scopedInstructions renders the harness prompt entries of conversation id,
// empty when there are none.
func (e *Engine) scopedInstructions(ctx context.Context, id string) (string, error) {
	if e.Harness == nil {
		return "", nil
	}
	snapshot, err := e.Harness.PromptSnapshot(ctx, id)
	if err != nil || snapshot.Text == "" {
		return "", err
	}
	return scopedText(snapshot), nil
}

func scopedText(snapshot harness.InstructionSnapshot) string {
	return "Scoped operational instructions (revision " + snapshot.Revision + "):\n" + snapshot.Text
}
