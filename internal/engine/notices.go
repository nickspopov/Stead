package engine

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

// appendGoalStatus adds the per-step goal block to the request's latest
// message and re-applies the blocks sent earlier in this run to their
// messages, so every request extends the previous one byte for byte. sent maps
// message IDs to blocks and lives for one run; nothing is stored, so the
// pinned system prompt and the stored history stay byte-stable.
func (e *Engine) appendGoalStatus(ctx context.Context, id string, history []store.Message, messages []provider.Message, sent map[int64]string) error {
	text, err := e.GoalPrompt(ctx, id)
	if err != nil {
		return err
	}
	if text != "" && len(history) > 0 {
		sent[history[len(history)-1].ID] = "\n\n[host goal-status] " + text
	}
	for i, m := range history {
		messages[i].Text += sent[m.ID]
	}
	return nil
}

// Names that every fresh kernel defines itself; they are never user state.
var kernelHostNames = []string{"stead", "bash", "attach_image", "edit"}

const restoreNoticeNames = 40

// takeRestoreNotice reports a checkpoint restore once, in the first tool
// result produced by the restored kernel.
func takeRestoreNotice(s *session, catalog skills.Catalog) string {
	if s.restored == nil {
		return ""
	}
	checkpoint := s.restored
	s.restored = nil
	return restoreNotice(*checkpoint, catalog)
}

func restoreNotice(checkpoint kernel.Checkpoint, catalog skills.Catalog) string {
	host := slices.Clone(kernelHostNames)
	for _, module := range catalog.PythonModules() {
		host = append(host, module.ImportName)
	}
	restored := make([]string, 0, len(checkpoint.Variables))
	for name := range checkpoint.Variables {
		restored = append(restored, name)
	}
	slices.Sort(restored)
	var lost []string
	for _, name := range checkpoint.Omitted {
		if !slices.Contains(host, name) {
			lost = append(lost, name)
		}
	}
	text := "[python-state-restored] The Python kernel was restarted before this cell (idle or capacity eviction, crash, or host restart) and its data checkpoint was restored. Restored names: " + boundedNames(restored) + "."
	if len(lost) > 0 {
		text += " Not restored (functions, classes, modules, objects or oversized values; re-create them if needed): " + boundedNames(lost) + "."
	}
	return text + " Imports, os.chdir and os.environ changes were reset. No earlier cell was replayed."
}

func boundedNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	if len(names) <= restoreNoticeNames {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:restoreNoticeNames], ", "), len(names)-restoreNoticeNames)
}
