package engine

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/nickspopov/stead/internal/processes"
	"github.com/nickspopov/stead/internal/tasks"
)

// A long conversation has hundreds of children and commands; whole, they do
// not fit one host result. Lists therefore keep at most this many
// ended ones and cut long texts.
const (
	maxListedEnded   = 100
	listPreviewRunes = 300
)

// newestEnded keeps, in order, every item that has not ended and the
// maxListedEnded that ended last.
func newestEnded[T any](items []T, ended func(T) bool, finishedNS func(T) int64) []T {
	var past []int
	for i, item := range items {
		if ended(item) {
			past = append(past, i)
		}
	}
	if len(past) <= maxListedEnded {
		return items
	}
	slices.SortStableFunc(past, func(a, b int) int { return cmp.Compare(finishedNS(items[b]), finishedNS(items[a])) })
	dropped := map[int]bool{}
	for _, i := range past[maxListedEnded:] {
		dropped[i] = true
	}
	var kept []T
	for i, item := range items {
		if !dropped[i] {
			kept = append(kept, item)
		}
	}
	return kept
}

func listPreview(text, whole string) string {
	head, cut := boundedTaskText(text, listPreviewRunes)
	if !cut {
		return text
	}
	return head + " [... cut; " + whole + " returns it whole]"
}

// listedAgents bounds the children, or the family, of conversation for a list.
func (e *Engine) listedAgents(ctx context.Context, conversation string, agents []tasks.Agent) ([]tasks.Agent, error) {
	parent, _, err := e.Tasks.Parent(ctx, conversation)
	if err != nil {
		return nil, err
	}
	unsettled, err := e.Tasks.UnsettledChildren(ctx, conversation)
	if err != nil {
		return nil, err
	}
	if parent != "" {
		siblings, err := e.Tasks.UnsettledChildren(ctx, parent)
		if err != nil {
			return nil, err
		}
		unsettled = append(unsettled, siblings...)
	}
	ended := func(a tasks.Agent) bool {
		switch a.Status {
		case "pending", "running", "waiting", "conversation":
			return false
		}
		return true
	}
	agents = newestEnded(agents, func(a tasks.Agent) bool {
		return ended(a) && a.ID != parent && !slices.Contains(unsettled, a.ID)
	}, func(a tasks.Agent) int64 { return a.FinishedNS })
	for i, a := range agents {
		whole := fmt.Sprintf("stead.agents.collect(targets=[%q])", a.ID)
		if a.ParentID != conversation {
			whole = fmt.Sprintf("stead.agents.observe(target=%q)", a.ID)
		}
		agents[i].Result = listPreview(a.Result, whole)
		// A due job of the child is queued without a change of the child's status.
		if ended(a) && slices.Contains(unsettled, a.ID) {
			activity, _, err := e.Tasks.Activity(ctx, a.ID)
			if err != nil {
				return nil, err
			}
			if activity == "pending" {
				agents[i].Status = "pending"
			}
		}
	}
	return agents, nil
}

func listedShells(handles []processes.Handle) []processes.Handle {
	handles = newestEnded(handles, func(h processes.Handle) bool { return !h.Running }, func(h processes.Handle) int64 { return h.FinishedAt.UnixNano() })
	for i, h := range handles {
		handles[i].Command = listPreview(h.Command, fmt.Sprintf("stead.call(\"shell.poll\", id=%q)", h.ID))
	}
	return handles
}
