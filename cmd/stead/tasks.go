package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"text/tabwriter"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const tasksUsage = `Usage: stead tasks [--name NAME] [--limit N] [--json]

Lists the agent's conversations, most recently active first: state, last activity (local time),
name and working directory. State is working (a run, queued input, subagents or shells anywhere in its
subtree), failed (stopped, or the newest run did not complete) or idle. --name shows one conversation. See docs/agent-api.md.`

// task is one line of stead tasks (and one JSON object with --json).
type task struct {
	ID           string     `json:"id"`
	Name         string     `json:"name"`
	CWD          string     `json:"cwd,omitempty"`
	State        string     `json:"state"`
	LastActivity *time.Time `json:"last_activity,omitempty"`
}

func tasksCommand(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("tasks", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), tasksUsage); flags.PrintDefaults() }
	home := flags.String("home", defaultHome(), "agent home")
	name := flags.String("name", "", "show only this conversation")
	limit := flags.Int("limit", 20, "most recently active conversations to show")
	asJSON := flags.Bool("json", false, "print JSON lines")
	if err := flags.Parse(args); err != nil {
		return usageError(err)
	}
	if flags.NArg() != 0 || *limit < 1 {
		return usageError(errors.New("stead tasks takes no arguments and --limit of at least 1"))
	}
	client, _, err := profileAPI(ctx, *home)
	if err != nil {
		return err
	}
	defer client.Close()
	var convs []localapi.Conversation
	if *name != "" {
		conv, found, err := conversationByName(ctx, client, *name)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no conversation named %q", *name)
		}
		convs = []localapi.Conversation{conv}
	} else if convs, err = recentConversations(ctx, client, *limit); err != nil {
		return err
	}
	table := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if !*asJSON {
		fmt.Fprintln(table, "STATE\tLAST\tNAME\tCWD")
	}
	for _, conv := range convs {
		t := task{ID: conv.ID, Name: conv.Name, CWD: conv.CWD, LastActivity: conv.LastActivityAt}
		if t.State, err = taskState(ctx, client, conv.ID); err != nil {
			return err
		}
		if *asJSON {
			data, _ := json.Marshal(t)
			fmt.Fprintf(out, "%s\n", data)
			continue
		}
		last, label := "-", conv.Name
		if t.LastActivity != nil {
			last = t.LastActivity.Local().Format(time.DateTime)
		}
		if label == "" {
			label = conv.Title + " (" + conv.ID + ")"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", t.State, last, label, conv.CWD)
	}
	return table.Flush()
}

// recentConversations reads every root and keeps the limit most recently active.
func recentConversations(ctx context.Context, client *localclient.Client, limit int) ([]localapi.Conversation, error) {
	var convs []localapi.Conversation
	cursor := ""
	for {
		page, err := client.Conversations(ctx, "", answerRows, cursor)
		if err != nil {
			return nil, err
		}
		convs = append(convs, page.Conversations...)
		if cursor = page.NextCursor; cursor == "" {
			break
		}
	}
	activity := func(c localapi.Conversation) time.Time {
		if c.LastActivityAt == nil {
			return time.Time{}
		}
		return *c.LastActivityAt
	}
	sort.SliceStable(convs, func(i, j int) bool { return activity(convs[i]).After(activity(convs[j])) })
	return convs[:min(limit, len(convs))], nil
}

// taskState is working (not settled), failed (stopped, or the newest run did
// not complete) or idle, from the daemon's settlement of the subtree.
func taskState(ctx context.Context, client *localclient.Client, conv string) (string, error) {
	settlement, err := client.Settled(ctx, conv)
	switch {
	case err != nil:
		return "", err
	case !settlement.Settled:
		return "working", nil
	case settlement.Stopped || settlement.LastRun != nil && settlement.LastRun.Status != "completed":
		return "failed", nil
	}
	return "idle", nil
}
