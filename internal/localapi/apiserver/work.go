package apiserver

import (
	"context"
	"net/http"
	"time"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
)

// profileWork is GET /work: the subagent trees of every root, bounded by
// MaxWorkAgents in total.
func (s *server) profileWork(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	work := localapi.ProfileWork{Trees: []localapi.WorkTree{}}
	if s.Engine.Tasks == nil {
		return writeJSON(w, http.StatusOK, work)
	}
	roots, err := s.Engine.Tasks.AgentRoots(ctx)
	if err != nil {
		return err
	}
	budget := limits.MaxWorkAgents
	for _, root := range roots {
		if budget == 0 {
			work.Truncated = true
			break
		}
		tree, err := s.workTree(ctx, root, budget)
		if err != nil {
			return err
		}
		budget -= len(tree.Agents)
		work.Truncated = work.Truncated || tree.Truncated
		work.Trees = append(work.Trees, tree)
	}
	return writeJSON(w, http.StatusOK, work)
}

// workTree walks the descendants of root breadth-first, parents before
// children, at most max agents.
func (s *server) workTree(ctx context.Context, root string, max int) (localapi.WorkTree, error) {
	tree := localapi.WorkTree{RootID: root, Agents: []localapi.WorkAgent{}}
	type level struct {
		id    string
		depth int
	}
	queue := []level{{root, 0}}
	for len(queue) > 0 && !tree.Truncated {
		parent := queue[0]
		queue = queue[1:]
		agents, err := s.Engine.Tasks.Collect(ctx, parent.id)
		if err != nil {
			return tree, err
		}
		for _, agent := range agents {
			if len(tree.Agents) == max {
				tree.Truncated = true
				break
			}
			node := localapi.WorkAgent{ID: agent.ID, ParentID: agent.ParentID, Depth: parent.depth + 1, Name: agent.Name, Status: agent.Status, Model: agent.Model, Thinking: agent.Thinking,
				Progress: agent.Progress, Result: boundedPtr(agent.Result, limits.MaxTextBytes), Error: boundedPtr(agent.Error, limits.MaxTextBytes)}
			if activity, elapsed, err := s.Engine.Tasks.Activity(ctx, agent.ID); err == nil {
				node.Activity, node.ElapsedSeconds = activity, elapsed
			}
			if count, last, err := s.Engine.Store.ToolActivity(ctx, agent.ID); err == nil {
				node.ToolCount, node.LastTool = count, last
			}
			tree.Agents = append(tree.Agents, node)
			queue = append(queue, level{agent.ID, parent.depth + 1})
		}
	}
	return tree, nil
}

// profileShells is GET /shells: shells of every conversation, running first,
// then newest, at most MaxWorkAgents. Persistent shells of idle roots are
// included.
func (s *server) profileShells(w http.ResponseWriter, r *http.Request) error {
	list := localapi.ShellList{Shells: []localapi.Shell{}}
	if s.Engine.Processes == nil {
		return writeJSON(w, http.StatusOK, list)
	}
	handles, err := s.Engine.Processes.ListAll(r.Context(), limits.MaxWorkAgents)
	if err != nil {
		return err
	}
	for _, h := range handles {
		list.Shells = append(list.Shells, shell(h.ID, h.OwnerID, h.Command, h.PID, h.Status, h.Running, h.ExitCode, h.Error, h.Persistent, h.Cwd, h.Generation, h.CreatedAt, h.FinishedAt))
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) cancelAgent(ctx context.Context, requestID, conversation string, p localapi.AgentCancelPayload) (localapi.Receipt, error) {
	return receipt(s.Host.CancelAgent(ctx, host.AgentCancelRequest{RequestID: requestID, ConversationID: conversation, ChildID: p.ChildID}))
}

func (s *server) cancelQueued(ctx context.Context, requestID, conversation string, p localapi.QueueCancelPayload) (localapi.Receipt, error) {
	return receipt(s.Host.CancelQueued(ctx, host.QueueCancelRequest{RequestID: requestID, ConversationID: conversation, WorkIDs: p.WorkIDs}))
}

// queueItems maps the pending inputs of a conversation for Snapshot.Queue.Items.
func (s *server) queueItems(ctx context.Context, conversation string) ([]localapi.QueueItem, error) {
	work, err := s.Host.QueueItems(ctx, conversation)
	if err != nil {
		return nil, err
	}
	items := make([]localapi.QueueItem, 0, len(work))
	for _, item := range work {
		items = append(items, localapi.QueueItem{WorkID: item.ID, Mode: item.Mode, Preview: bounded(item.Prompt, len(item.Prompt), localapi.MaxQueuePreviewBytes),
			CreatedAt: time.Unix(0, item.CreatedNS).UTC()})
	}
	return items, nil
}

func (s *server) settled(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	observed, err := s.Host.Settlement(ctx, id)
	if err != nil {
		return err
	}
	view := observed.View
	out := localapi.Settlement{ConversationID: id, Settled: len(observed.Reasons) == 0, Reasons: append([]string{}, observed.Reasons...),
		HighWater: view.LastMessageID, LastWorkStatus: observed.LastWorkStatus, LastWorkError: observed.LastWorkError, Stopped: observed.Stopped}
	if view.RunID != "" {
		out.LastRun = &localapi.RunState{ID: view.RunID, Status: view.RunStatus, StartedAt: nsTime(view.RunStartedNS), FinishedAt: nsTime(view.RunFinishedNS)}
	}
	return writeJSON(w, http.StatusOK, out)
}
