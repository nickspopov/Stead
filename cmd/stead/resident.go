package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const residentUsage = `Usage: stead resident message [--request ID] [--json] MESSAGE|-

Queues MESSAGE (stdin with -) as one turn of this agent's Resident while it is on. It never creates
or turns on a Resident, never changes Slack routing and never targets another conversation. It
prints the admission receipt only: the turn runs later, and whatever the Resident answers goes
where its own reply settings send it; nothing is printed here or posted by this command. A repeat
with the same --request prints the first receipt marked duplicate. Exit 0 once queued, 1 when
there is no Resident, it is off, or on failure, 2 on usage errors.`

func residentCommand(ctx context.Context, args []string, stdin io.Reader, out io.Writer) error {
	if len(args) == 0 || args[0] != "message" {
		if len(args) > 0 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
			_, err := fmt.Fprintln(out, residentUsage)
			return err
		}
		return usageError(errors.New("usage: stead resident message [--request ID] [--json] MESSAGE|-"))
	}
	flags := flag.NewFlagSet("resident message", flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), residentUsage); flags.PrintDefaults() }
	home := flags.String("home", defaultHome(), "agent home")
	request := flags.String("request", "", "request ID; repeat it to retry without queueing twice")
	asJSON := flags.Bool("json", false, "print a JSON line")
	positional, err := parseInterspersed(flags, args[1:])
	if err != nil {
		return usageError(err)
	}
	if len(positional) != 1 {
		return usageError(errors.New("give one MESSAGE (or - for stdin)"))
	}
	text := positional[0]
	if text == "-" {
		data, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		text = string(data)
	}
	if !utf8.ValidString(text) {
		return usageError(errors.New("MESSAGE must be valid UTF-8"))
	}
	if strings.TrimSpace(text) == "" {
		return usageError(errors.New("empty message"))
	}
	if *request == "" {
		*request = requestID("resident")
	}
	client, agent, err := profileAPI(ctx, *home)
	if err != nil {
		return err
	}
	defer client.Close()
	receipt, err := residentMessage(ctx, client, *request, text)
	if err != nil {
		return err
	}
	status := "queued"
	if receipt.Duplicate {
		status = "duplicate"
	}
	v := newView(out, agent, false, *asJSON)
	v.emit(event{Type: "receipt", ID: receipt.ConversationID, RequestID: receipt.RequestID, WorkID: receipt.WorkID, Mode: receipt.Mode, Status: receipt.WorkStatus, Duplicate: receipt.Duplicate},
		"%s: Resident %s request %s work %s (%s); not delivered by this command, its reply is not printed here", status, receipt.ConversationID, receipt.RequestID, receipt.WorkID, receipt.WorkStatus)
	return v.err
}

// residentMessage admits text to the Resident at the epoch it was seen, so
// an Off and On in between refuses it instead of reaching the new epoch. The
// daemon binds the request ID to the Resident, epoch and text: an exact retry
// returns the original receipt, also while Off; any other reuse is refused.
func residentMessage(ctx context.Context, client *localclient.Client, request, text string) (localapi.Receipt, error) {
	resident, ok, err := client.Resident(ctx)
	switch {
	case err != nil:
		return localapi.Receipt{}, err
	case !ok:
		return localapi.Receipt{}, errors.New("no Resident in this profile; nothing was sent or queued")
	}
	receipt, err := client.SubmitResident(ctx, request, resident, text)
	var apiErr *localclient.Error
	switch {
	case errors.As(err, &apiErr) && apiErr.Code == localapi.CodeReadOnly && resident.Mode != "on":
		return localapi.Receipt{}, fmt.Errorf("the Resident is %s; nothing was sent or queued", resident.Mode)
	case errors.As(err, &apiErr) && apiErr.Code == localapi.CodeReadOnly:
		return localapi.Receipt{}, errors.New("the Resident turned off before the message was queued; nothing was sent or queued")
	case errors.As(err, &apiErr) && apiErr.Code == localapi.CodeConflict:
		return localapi.Receipt{}, fmt.Errorf("request %s was already used for another message, conversation or Resident epoch; nothing was sent or queued", request)
	case errors.As(err, &apiErr):
		return localapi.Receipt{}, fmt.Errorf("resident message (request %s): %w", request, err)
	case err != nil:
		return localapi.Receipt{}, fmt.Errorf("resident message (request %s): outcome unknown, retry with --request %s: %w", request, request, err)
	}
	return receipt, nil
}
