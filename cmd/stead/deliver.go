package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const deliverUsage = `Usage: stead deliver --channel NAME (--name CONV | --conversation ID) --id KEY [--from SENDER] [--trust peer|external] [--cwd DIR] [--json] MESSAGE|-

Admits MESSAGE (stdin with -) from an external program to a conversation of the running agent as
channel work, not owner input: the turn opens with [channel NAME from SENDER (TRUST)]. --name
reuses the conversation with that name, else creates it (in --cwd). The message runs as the next
turn and waits while the conversation works. One --channel and --id is admitted at most once per
agent: a repeat, also to another conversation, prints the first receipt marked duplicate. Exit 0
once the message is durably admitted, 1 on failure, 2 on usage errors (also invalid UTF-8).
See docs/agent-api.md.`

func deliverCommand(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("deliver", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), deliverUsage); flags.PrintDefaults() }
	home := flags.String("home", defaultHome(), "agent home")
	cwd := flags.String("cwd", "", "working directory of a new conversation")
	var p localapi.ChannelPayload
	flags.StringVar(&p.Channel, "channel", "", "channel name")
	flags.StringVar(&p.ID, "id", "", "message ID, unique within the channel")
	flags.StringVar(&p.Sender, "from", "", "sender shown in the label")
	flags.StringVar(&p.Trust, "trust", "external", "sender trust: peer or external")
	var s streamFlags
	selectorVar(flags, &s.name, "name", "conversation `name`")
	selectorVar(flags, &s.conversation, "conversation", "conversation `ID`")
	flags.BoolVar(&s.json, "json", false, "print a JSON line")
	positional, err := parseInterspersed(flags, args)
	if err != nil {
		return usageError(err)
	}
	switch {
	case (s.name == "") == (s.conversation == ""):
		return usageError(errors.New("give exactly one of --name and --conversation"))
	case !localapi.ValidChannelName(p.Channel):
		return usageError(errors.New("--channel must be 1..64 characters [A-Za-z0-9._-]"))
	case p.ID == "" || len(p.ID) > localapi.MaxChannelIDBytes:
		return usageError(fmt.Errorf("--id must be 1..%d bytes", localapi.MaxChannelIDBytes))
	case p.Trust != "peer" && p.Trust != "external":
		return usageError(errors.New("--trust must be peer or external"))
	case len(positional) != 1:
		return usageError(errors.New("give one MESSAGE (or - for stdin)"))
	}
	p.Text = positional[0]
	if p.Text == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		p.Text = string(data)
	}
	if !utf8.ValidString(p.Text) || !utf8.ValidString(p.ID) || !utf8.ValidString(p.Sender) {
		return usageError(errors.New("MESSAGE, --id and --from must be valid UTF-8"))
	}
	if strings.TrimSpace(p.Text) == "" {
		return usageError(errors.New("empty message"))
	}
	if *cwd != "" {
		if *cwd, err = filepath.Abs(*cwd); err != nil {
			return err
		}
	}
	client, agent, err := profileAPI(ctx, *home)
	if err != nil {
		return err
	}
	defer client.Close()
	conv, err := deliverConversation(ctx, client, s, *cwd, p)
	if err != nil {
		return err
	}
	receipt, err := client.Deliver(ctx, conv.ID, p)
	if err != nil {
		return fmt.Errorf("deliver (request %s): %w", localapi.ChannelRequestID(p.Channel, p.ID), err)
	}
	if receipt.ConversationID != conv.ID {
		snapshot, err := client.Snapshot(ctx, receipt.ConversationID, 1)
		if err != nil {
			return err
		}
		conv = snapshot.Conversation
	}
	duplicate := ""
	if receipt.Duplicate {
		duplicate = " duplicate"
	}
	v := newView(out, agent, false, s.json)
	v.emit(event{Type: "receipt", ID: conv.ID, Name: conv.Name, CWD: conv.CWD, RequestID: receipt.RequestID, WorkID: receipt.WorkID, Mode: receipt.Mode, Status: receipt.WorkStatus, Duplicate: receipt.Duplicate},
		"accepted: conversation %s name %q cwd %s work %s mode %s%s", conv.ID, conv.Name, conv.CWD, receipt.WorkID, receipt.Mode, duplicate)
	return v.err
}

// deliverConversation is the conversation an admitted channel message went
// to, so a repeat never creates its --name target; else as for stead ask.
func deliverConversation(ctx context.Context, client *localclient.Client, s streamFlags, cwd string, p localapi.ChannelPayload) (localapi.Conversation, error) {
	prior, err := client.Receipt(ctx, localapi.ChannelRequestID(p.Channel, p.ID))
	var apiErr *localclient.Error
	switch {
	case err == nil && prior.Status == localapi.ReceiptAccepted:
		snapshot, err := client.Snapshot(ctx, prior.ConversationID, 1)
		return snapshot.Conversation, err
	case err != nil && !(errors.As(err, &apiErr) && apiErr.Status == 404):
		return localapi.Conversation{}, err
	}
	return askConversation(ctx, client, s, cwd, requestID("deliver"))
}
