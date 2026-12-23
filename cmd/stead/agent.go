package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/nickspopov/stead/internal/agentimport"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/profiles"
	"github.com/nickspopov/stead/internal/service"
)

const agentUsage = `Usage: stead agent COMMAND [--root ROOT]   (root default $STEAD_ROOT, else ~/.stead)

  list [--json]                     agents under the root; * marks the current one
  create NAME [--id ID] [--model PROVIDER/MODEL] [--role TEXT] [--from ID] [--copy FILES]
                                    new agent; copies human.md from default unless --copy ""
  import --source DIR --source-id AGENT --id NEW-ID [--model PROVIDER/MODEL] [--apply]
                                    preview a local-code snapshot; --apply creates a stopped profile
  switch ID                         make ID the current agent of stead commands (<root>/current-agent)
  rename ID NAME                    change the display name (the id stays)
  stop ID | start ID                stop or start an agent of the host
  delete ID                         archive the agent to <root>/archive/ (not default)

Import uses files only; a running host sees the new profile on its next start.
Other changes go through the local API when the host is running.
Other commands select an agent with --agent ID or $STEAD_AGENT.`

// selectedAgent is the --agent of the current command line (or $STEAD_AGENT)
// and homeGiven reports an explicit --home; see selectAgent.
var (
	selectedAgent string
	homeGiven     bool
)

// valueFlags are the value-taking flags of the commands selectAgent scans
// (besides agent): their separate value is never read as a flag.
var valueFlags = map[string]bool{"home": true, "message": true, "conversation": true, "python": true, "node": true, "repo": true, "model": true,
	"provider": true, "thinking": true, "server": true, "out": true, "name": true, "events": true, "n": true, "last": true, "root": true}

// selectAgent takes --agent ID out of args, else uses $STEAD_AGENT. The flag
// cannot be combined with --home; $STEAD_AGENT yields to an explicit --home.
func selectAgent(args []string) ([]string, error) {
	var rest []string
	id, flagged, home := "", false, false
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if !strings.HasPrefix(args[i], "-") || args[i] == "--" {
			rest = append(rest, args[i])
			continue
		}
		switch name {
		case "agent":
			if !hasValue {
				if i+1 == len(args) {
					return nil, errors.New("flag needs an argument: --agent")
				}
				i++
				value = args[i]
			}
			id, flagged = value, true
			continue
		case "home":
			home = true
		}
		rest = append(rest, args[i])
		if valueFlags[name] && !hasValue && i+1 < len(args) {
			i++
			rest = append(rest, args[i])
		}
	}
	if flagged && home {
		return nil, errors.New("--agent and --home select the same thing; give one")
	}
	if !flagged && !home {
		id = os.Getenv("STEAD_AGENT")
	}
	if id != "" {
		if root := defaultRoot(); !profiles.Exists(root, id) {
			return nil, fmt.Errorf("agent %q not found under %s (stead agent list)", id, root)
		}
	}
	selectedAgent, homeGiven = id, home
	return rest, nil
}

// defaultHome resolves the agent home of a command without --home:
// --agent > $STEAD_AGENT > $STEAD_HOME (set in a hosted profile's kernels) >
// <root>/current-agent > <root>/agents/default.
func defaultHome() string {
	root := defaultRoot()
	if selectedAgent != "" {
		return profiles.Home(root, selectedAgent)
	}
	if home := os.Getenv("STEAD_HOME"); home != "" {
		return home
	}
	return profiles.Home(root, currentAgent(root))
}

// homeImplicit reports that nothing selected an agent: the command falls
// back to the root's current agent.
func homeImplicit() bool { return !homeGiven && selectedAgent == "" && os.Getenv("STEAD_HOME") == "" }

// currentAgent is the id in <root>/current-agent, else default. A stale entry
// (archived or invalid) falls back to default.
func currentAgent(root string) string {
	data, err := os.ReadFile(filepath.Join(root, "current-agent"))
	if id := strings.TrimSpace(string(data)); err == nil && profiles.Exists(root, id) {
		return id
	}
	return profiles.DefaultID
}

// isHostRoot reports a root with host.json.
func isHostRoot(dir string) bool {
	_, err := os.Stat(filepath.Join(dir, "host.json"))
	return err == nil
}

// hostAPI returns a client of the root's running host, or nil when it is not
// reachable (files are then changed directly).
func hostAPI(ctx context.Context, root string) *localclient.Client {
	client, err := localclient.New(root)
	if err != nil {
		return nil
	}
	if _, err = client.Profiles(ctx); err != nil {
		client.Close()
		return nil
	}
	return client
}

// profileAPI is the local API of home: its own daemon, or for a profile home
// under a host root the host's API scoped to that profile.
func profileAPI(ctx context.Context, home string) (client *localclient.Client, id string, err error) {
	socketHome, id := home, localapi.DefaultProfile
	if root, hosted := hostedRoot(home); hosted {
		socketHome, id = root, filepath.Base(home)
	}
	if client, err = localclient.New(socketHome); errors.Is(err, os.ErrNotExist) {
		if socketHome != home {
			return nil, "", errors.New("Stead is not running. Start it with: stead host start")
		}
		return nil, "", fmt.Errorf("Stead is not running for %s. Start it with: stead daemon --home %s", home, home)
	} else if err != nil {
		return nil, "", err
	}
	return client.Profile(id), id, nil
}

// liveInfo is /v1/info for home's daemon. Under a host that describes the
// primary profile, so a hosted profile's default model comes from its
// config.json, where model.set_default saves it.
func liveInfo(ctx context.Context, client *localclient.Client, home string) (localapi.Info, error) {
	info, err := client.Info(ctx)
	if _, hosted := hostedRoot(home); err != nil || !hosted {
		return info, err
	}
	var c config
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	info.DefaultModel = localapi.ModelSelection{Provider: c.Provider, Model: c.Model, Thinking: c.Thinking}
	return info, err
}

func agentCommand(args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprintln(out, agentUsage)
		return nil
	}
	command := args[0]
	flags := flag.NewFlagSet("agent "+command, flag.ContinueOnError)
	flags.Usage = func() { fmt.Fprintln(flags.Output(), agentUsage) }
	root := flags.String("root", defaultRoot(), "Stead root")
	var asJSON *bool
	var create profiles.CreateOptions
	var imp agentimport.Options
	var copyFiles string
	switch command {
	case "import":
		flags.StringVar(&imp.Source, "source", "", "offline local-code snapshot directory")
		flags.StringVar(&imp.AgentID, "source-id", "", "source agent identifier")
		flags.StringVar(&imp.ID, "id", "", "new profile identifier")
		flags.StringVar(&imp.Model, "model", "", "target provider/model (defaults to the default profile's)")
		flags.BoolVar(&imp.Apply, "apply", false, "publish the new profile, stopped")
	case "list":
		asJSON = flags.Bool("json", false, "print JSON")
	case "create":
		flags.StringVar(&create.ID, "id", "", "agent id (default: derived from NAME)")
		flags.StringVar(&create.Model, "model", "", "default model PROVIDER/MODEL (default: the --from agent's)")
		flags.StringVar(&create.Role, "role", "", "one-line role written to persona.md")
		flags.StringVar(&create.From, "from", "", "agent whose model and memory files to copy (default: default)")
		flags.StringVar(&copyFiles, "copy", "human.md", "comma-separated root memory files to copy; \"\" copies none")
	case "switch", "rename", "stop", "start", "delete":
	default:
		return fmt.Errorf("unknown agent command %q; see stead agent --help", command)
	}
	var positional []string
	rest := args[1:]
	for {
		if err := flags.Parse(rest); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		positional, rest = append(positional, flags.Arg(0)), flags.Args()[1:]
	}
	want := map[string]int{"list": 0, "create": 1, "rename": 2}[command]
	if command == "switch" || command == "stop" || command == "start" || command == "delete" {
		want = 1
	}
	if len(positional) != want {
		return fmt.Errorf("stead agent %s takes %d argument(s); see stead agent --help", command, want)
	}
	absolute, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	ctx := context.Background()
	if command == "import" {
		report, err := agentimport.Run(ctx, absolute, imp)
		if err != nil {
			return err
		}
		fmt.Fprint(out, report)
		if imp.Apply {
			fmt.Fprintf(out, "\nCreated stopped profile %s. A running host must restart to discover it. Review before running stead agent start %s.\n", imp.ID, imp.ID)
		} else {
			fmt.Fprintln(out, "\nPreview only. No profile created. Repeat with --apply to import.")
		}
		return nil
	}
	client := hostAPI(ctx, absolute)
	if client != nil {
		defer client.Close()
	}
	if command != "list" && command != "create" && !profiles.Exists(absolute, positional[0]) {
		return fmt.Errorf("agent %q not found under %s (stead agent list)", positional[0], absolute)
	}
	switch command {
	case "list":
		return listAgents(ctx, out, client, absolute, *asJSON)
	case "create":
		create.Name = positional[0]
		flags.Visit(func(f *flag.Flag) {
			if f.Name == "copy" {
				create.Copy = []string{}
				for _, file := range strings.Split(copyFiles, ",") {
					if file = strings.TrimSpace(file); file != "" {
						create.Copy = append(create.Copy, file)
					}
				}
			}
		})
		created := ""
		if client != nil {
			var profile localapi.Profile
			err = client.Do(ctx, http.MethodPost, "/v1/profiles", createBody(create), &profile)
			created = profile.ID
		} else {
			created, err = profiles.Create(ctx, absolute, create)
		}
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Created agent %s at %s\n", created, profiles.Home(absolute, created))
		if client == nil {
			fmt.Fprintln(out, "The host is not running; the agent starts with it.")
		}
		return nil
	case "switch":
		if err = os.WriteFile(filepath.Join(absolute, "current-agent"), []byte(positional[0]+"\n"), 0600); err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Current agent: %s\n", positional[0])
		return err
	case "rename":
		if client != nil {
			err = client.Profile(positional[0]).Do(ctx, http.MethodPatch, profilePath(positional[0], ""), map[string]string{"name": positional[1]}, nil)
		} else {
			err = profiles.Rename(absolute, positional[0], positional[1])
		}
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "Renamed agent %s to %q\n", positional[0], strings.TrimSpace(positional[1]))
		return err
	case "stop", "start":
		return agentLifecycle(ctx, out, client, absolute, positional[0], command)
	default: // delete
		var archived string
		if client != nil {
			var profile struct {
				Archive string `json:"archive"`
			}
			err = client.Profile(positional[0]).Do(ctx, http.MethodDelete, profilePath(positional[0], ""), nil, &profile)
			archived = profile.Archive
		} else {
			archived, err = profiles.Archive(absolute, positional[0], time.Now())
		}
		if err != nil {
			return err
		}
		if currentAgent(absolute) == profiles.DefaultID {
			os.Remove(filepath.Join(absolute, "current-agent"))
		}
		_, err = fmt.Fprintf(out, "Archived agent %s to %s\n", positional[0], filepath.Join(absolute, "archive", archived))
		return err
	}
}

// createBody is the POST /v1/profiles request body; empty
// fields are left to the host's defaults.
func createBody(o profiles.CreateOptions) map[string]any {
	body := map[string]any{"name": o.Name}
	for key, value := range map[string]string{"id": o.ID, "role": o.Role, "model": o.Model, "from": o.From} {
		if value != "" {
			body[key] = value
		}
	}
	if o.Copy != nil {
		body["copy"] = o.Copy
	}
	return body
}

func profilePath(id, action string) string {
	path := "/v1/profiles/" + url.PathEscape(id)
	if action != "" {
		path += "/" + action
	}
	return path
}

// agentLifecycle stops, starts or (host only) restarts a profile: live
// through the host API, else by recording the intent the host honours at its
// next start.
func agentLifecycle(ctx context.Context, out io.Writer, client *localclient.Client, root, id, action string) error {
	if client != nil {
		var profile localapi.Profile
		if err := client.Profile(id).Do(ctx, http.MethodPost, profilePath(id, action), struct{}{}, &profile); err != nil {
			return err
		}
		_, err := fmt.Fprintf(out, "Agent %s: %s\n", id, profile.State)
		return err
	}
	intent := map[string]string{"stop": "stopped", "start": "running"}[action]
	err := profiles.SetIntent(root, id, intent)
	if errors.Is(err, service.ErrOwned) {
		return fmt.Errorf("agent %s is owned by a process outside a reachable host; stop that process (stead stop --home %s)", id, profiles.Home(root, id))
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Agent %s: intent %s; the host applies it at its next start\n", id, intent)
	return err
}

type agentRow struct {
	localapi.Profile
	Current bool `json:"current"`
}

// agentRows lists the root's agents from the running host, else from files.
func agentRows(ctx context.Context, client *localclient.Client, root string) ([]agentRow, error) {
	current := currentAgent(root)
	var list []localapi.Profile
	if client != nil {
		listed, err := client.Profiles(ctx)
		if err != nil {
			return nil, err
		}
		list = listed.Profiles
	} else {
		ids, err := profiles.IDs(root)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			list = append(list, offlineProfile(root, id))
		}
	}
	rows := make([]agentRow, len(list))
	for i, p := range list {
		rows[i] = agentRow{p, p.ID == current}
	}
	return rows, nil
}

// offlineProfile describes a profile of a root without a running host. State
// is "stopped" for a stopped intent, else "not running".
func offlineProfile(root, id string) localapi.Profile {
	p := localapi.Profile{ID: id, Name: id, State: "not running"}
	var c config
	data, err := os.ReadFile(filepath.Join(profiles.Home(root, id), "config.json"))
	if err == nil {
		err = json.Unmarshal(data, &c)
	}
	if err != nil {
		p.State, p.Error = profileFailed, "config.json: "+err.Error()
		return p
	}
	p.Name = profileName(id, c.Name)
	if c.Provider != "" && c.Model != "" {
		p.Model = c.Provider + "/" + c.Model
	}
	if status, err := service.ReadStatus(profiles.Home(root, id)); err == nil && status.Intent == "stopped" {
		p.State = profileStopped
	}
	return p
}

func listAgents(ctx context.Context, out io.Writer, client *localclient.Client, root string, asJSON bool) error {
	rows, err := agentRows(ctx, client, root)
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"root": root, "host_running": client != nil, "agents": rows})
	}
	if client == nil {
		fmt.Fprintf(out, "Root: %s (host not running)\n", root)
	} else {
		fmt.Fprintf(out, "Root: %s (host running)\n", root)
	}
	return printAgentRows(out, rows)
}

func printAgentRows(out io.Writer, rows []agentRow) error {
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "\tID\tNAME\tSTATE\tMODEL\tSLACK")
	for _, r := range rows {
		mark, slack := "", "-"
		if r.Current {
			mark = "*"
		}
		if r.Slack != nil {
			slack = "configured"
			if r.Slack.Connected {
				slack = "connected"
			} else if r.Slack.Error != "" {
				slack = "error: " + r.Slack.Error
			}
		}
		state := r.State
		if r.Error != "" {
			state += ": " + r.Error
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", mark, r.ID, r.Name, state, r.Model, slack)
	}
	return w.Flush()
}

// rootStatus summarises a host root: the host service and every agent.
func rootStatus(out io.Writer, root string, asJSON bool) error {
	ctx := context.Background()
	status, statusErr := service.Request(ctx, root, "status")
	if statusErr != nil {
		status, statusErr = service.ReadStatus(root)
	}
	client := hostAPI(ctx, root)
	if client != nil {
		defer client.Close()
	}
	rows, err := agentRows(ctx, client, root)
	if err != nil {
		return err
	}
	if asJSON {
		summary := map[string]any{"root": root, "host_running": client != nil, "agents": rows}
		if statusErr == nil {
			if web := hostWebStatus(status); web != nil {
				summary["web"] = web
			}
			status.Details = nil
			summary["service"] = status
		}
		return json.NewEncoder(out).Encode(summary)
	}
	fmt.Fprintln(out, "Root:", root)
	switch {
	case errors.Is(statusErr, os.ErrNotExist):
		fmt.Fprintln(out, "Host: never started")
	case statusErr != nil:
		fmt.Fprintln(out, "Host: unknown:", statusErr)
	case status.Running:
		fmt.Fprintf(out, "Host: running (%s, pid %d)\n", status.State, status.PID)
	default:
		fmt.Fprintf(out, "Host: not running (intent %s, last state %s)\n", status.Intent, status.State)
	}
	if client != nil {
		fmt.Fprintln(out, "Daemon API: reachable")
	} else {
		fmt.Fprintln(out, "Daemon API: not reachable")
	}
	if web := hostWebStatus(status); web != nil {
		if web.Error == "" {
			fmt.Fprintf(out, "Web: http://%s\n", web.Listen)
		} else {
			fmt.Fprintf(out, "Web: not available, retrying: %s\n", web.Error)
		}
	}
	fmt.Fprintln(out, "Agents (stead status --agent ID for one):")
	if err = printAgentRows(out, rows); err != nil {
		return err
	}
	return printRelease(out)
}

// hostWebStatus is details.web of a live host status, or nil.
func hostWebStatus(status service.Status) *webStatus {
	details, _ := status.Details.(map[string]any)
	raw, ok := details["web"]
	if !ok {
		return nil
	}
	data, _ := json.Marshal(raw)
	var web webStatus
	if json.Unmarshal(data, &web) != nil {
		return nil
	}
	return &web
}

// hostedStatus describes one agent of a host root through the host's API,
// else from its files.
func hostedStatus(out io.Writer, root, id string) error {
	ctx := context.Background()
	client := hostAPI(ctx, root)
	if client != nil {
		defer client.Close()
	}
	rows, err := agentRows(ctx, client, root)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "Agent: %s (host root %s)\n", id, root)
	for _, r := range rows {
		if r.ID == id {
			state := r.State
			if r.Error != "" {
				state += ": " + r.Error
			}
			fmt.Fprintf(out, "Agent state: %s\n", state)
		}
	}
	if client != nil {
		fmt.Fprintln(out, "Daemon API: reachable through the host")
	} else {
		fmt.Fprintln(out, "Daemon API: not reachable (host not running)")
	}
	var c config
	if data, err := os.ReadFile(filepath.Join(profiles.Home(root, id), "config.json")); err == nil && json.Unmarshal(data, &c) == nil {
		fmt.Fprintln(out, "Default model:", modelSelection{Provider: c.Provider, Model: c.Model, Thinking: c.Thinking})
	}
	return printRelease(out)
}
