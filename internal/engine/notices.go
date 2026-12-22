package engine

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/skills"
	"github.com/nickspopov/stead/internal/store"
)

// stepNotes are the host notes a run adds to the latest message of each
// request: the goal block and the context notice. They are re-applied to their
// messages on later requests of the run, so every request extends the previous
// one byte for byte; nothing is stored, so the pinned system prompt and the
// stored history stay byte-stable.
type stepNotes struct{ goal, context map[int64]string }

func (n stepNotes) size(history []store.Message) int {
	total := 0
	for _, m := range history {
		total += len(n.goal[m.ID]) + len(n.context[m.ID])
	}
	return total
}

// add attaches this step's goal block and notice to the latest message and
// applies every note to the request. With a budget, notes retained from
// earlier steps are dropped first when the request would exceed the hard
// input limit, then the notice; if the goal block alone does not fit, the
// request is not sent.
func (n stepNotes) add(history []store.Message, messages []provider.Message, goal, notice string, budget *contextmanager.Budget) (noticeSent bool, err error) {
	if len(history) == 0 {
		return false, nil
	}
	if goal != "" {
		goal = "\n\n[host goal-status] " + goal
	}
	if notice != "" {
		notice = "\n\n" + notice
	}
	last := history[len(history)-1].ID
	if budget != nil {
		delete(n.goal, last)
		delete(n.context, last)
		fits := func(extra int) bool { return budget.EstimatedInputTokens+extra <= budget.InputLimit }
		if !fits(n.size(history) + len(goal) + len(notice)) {
			clear(n.goal)
			clear(n.context)
		}
		if !fits(len(goal) + len(notice)) {
			notice = ""
		}
		if !fits(len(goal)) {
			return false, fmt.Errorf("the goal status needs %d more bytes than the %d-token input limit leaves: %w", budget.EstimatedInputTokens+len(goal)-budget.InputLimit, budget.InputLimit, contextmanager.ErrBudget)
		}
	}
	if goal != "" {
		n.goal[last] = goal
	}
	if notice != "" {
		n.context[last] = notice
	}
	for i, m := range history {
		messages[i].Text += n.context[m.ID] + n.goal[m.ID]
	}
	return notice != "", nil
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
	restored, bound := slices.Sorted(maps.Keys(checkpoint.Variables)), slices.Sorted(maps.Keys(checkpoint.Bindings))
	var lost []string
	for _, name := range checkpoint.Omitted {
		if !slices.Contains(host, name) {
			lost = append(lost, name)
		}
	}
	text := "[python-state-restored] The Python kernel was restarted before this cell (idle or capacity eviction, crash, or host restart) and its data checkpoint was restored. Restored names: " + boundedNames(restored) + "."
	if len(bound) > 0 {
		text += " Standard-library imports and paths bound again: " + boundedNames(bound) + "."
	}
	if len(lost) > 0 {
		text += " Not restored (functions, classes, modules, objects or oversized values; re-create them if needed): " + boundedNames(lost) + "."
	}
	return text + " os.chdir, os.environ and changes inside modules were reset. No earlier cell was replayed."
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
