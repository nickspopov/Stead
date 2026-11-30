package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
)

const agentSlackUsage = "usage: stead agent slack ID manifest|set-tokens [--root ROOT]"

// agentSlackCommand is `stead agent slack ID manifest|set-tokens`.
func agentSlackCommand(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet("agent slack", flag.ContinueOnError)
	root := flags.String("root", defaultRoot(), "Stead root holding agents/<id>/")
	var positional []string
	for len(args) > 0 {
		if err := flags.Parse(args); err != nil {
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
	if len(positional) != 2 {
		return errors.New(agentSlackUsage)
	}
	id, action := positional[0], positional[1]
	if !profileIDPattern.MatchString(id) {
		return fmt.Errorf("agent id must match %s", profileIDPattern)
	}
	home := filepath.Join(*root, "agents", id)
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		return fmt.Errorf("agent %s: %w", id, err)
	}
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return fmt.Errorf("agent %s config.json: %w", id, err)
	}
	switch action {
	case "manifest":
		manifest, err := json.MarshalIndent(slackManifest(id, c), "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintln(stdout, string(manifest))
		return err
	case "set-tokens":
		return setSlackTokens(home, id, c, stdin, stdout, stderr)
	}
	return errors.New(agentSlackUsage)
}

// slackManifest is the Slack app manifest for one agent: the scopes and events
// the transport in internal/slack uses, Socket Mode, and the agent's slash command.
func slackManifest(id string, c config) map[string]any {
	name := (&hostProfile{id: id, config: c}).name()
	command := slackCommand(id, c)
	return map[string]any{
		"display_information": map[string]any{"name": name, "description": name + ", the owner's Stead agent"},
		"features": map[string]any{
			"app_home":   map[string]any{"home_tab_enabled": false, "messages_tab_enabled": true, "messages_tab_read_only_enabled": false},
			"bot_user":   map[string]any{"display_name": id, "always_online": true},
			"agent_view": map[string]any{"agent_description": name + ", the owner's personal assistant running in Stead."},
			"slash_commands": []map[string]any{{"command": command, "description": name + " owner controls",
				"usage_hint": "help | status | stop ROUTE_ID | new ROUTE_ID | model [provider/model [thinking]]", "should_escape": false}},
		},
		"oauth_config": map[string]any{"scopes": map[string]any{"bot": []string{
			"app_mentions:read", "assistant:write", "canvases:read", "canvases:write",
			"channels:history", "channels:read", "chat:write", "commands",
			"files:read", "files:write", "groups:history", "groups:read",
			"im:history", "im:read", "im:write", "lists:read", "lists:write",
			"mpim:history", "mpim:read", "reactions:write", "users:read",
		}}},
		"settings": map[string]any{
			"event_subscriptions": map[string]any{"bot_events": []string{
				"agent_session_stopped", "app_mention", "file_shared",
				"message.channels", "message.groups", "message.im", "message.mpim",
			}},
			"interactivity":          map[string]any{"is_enabled": false},
			"org_deploy_enabled":     false,
			"socket_mode_enabled":    true,
			"token_rotation_enabled": false,
		},
	}
}

var (
	tokenPattern = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	// securityTool is macOS Keychain's CLI; tests replace it with a fake.
	securityTool = "/usr/bin/security"
)

// setSlackTokens reads the bot and app tokens (without echo on a terminal),
// stores them in the Keychain as stead-slack-bot:ID and stead-slack-app:ID and
// writes the keychain: references into the agent's config.json. Tokens are
// never printed and never passed on a command line.
func setSlackTokens(home, id string, c config, stdin io.Reader, stdout, stderr io.Writer) error {
	reader := bufio.NewReader(stdin)
	terminal := false
	if file, ok := stdin.(*os.File); ok {
		info, err := file.Stat()
		terminal = err == nil && info.Mode()&os.ModeCharDevice != 0
	}
	if terminal {
		if err := stty(stdin, "-echo"); err != nil {
			return fmt.Errorf("disable terminal echo: %w", err)
		}
		// Ctrl-C at a prompt skips defers; restore echo before exiting.
		interrupt := make(chan os.Signal, 1)
		signal.Notify(interrupt, os.Interrupt, syscall.SIGTERM)
		finished := make(chan struct{})
		defer func() {
			signal.Stop(interrupt)
			close(finished)
			stty(stdin, "echo")
		}()
		go func() {
			select {
			case <-interrupt:
				stty(stdin, "echo")
				fmt.Fprintln(stderr)
				os.Exit(130)
			case <-finished:
			}
		}()
	}
	read := func(prompt, prefix string) (string, error) {
		if terminal {
			fmt.Fprint(stderr, prompt)
			defer fmt.Fprintln(stderr)
		}
		line, err := reader.ReadString('\n')
		if err != nil && (!errors.Is(err, io.EOF) || line == "") {
			return "", fmt.Errorf("read %s: %w", strings.TrimSuffix(prompt, ": "), err)
		}
		token := strings.TrimSpace(line)
		// The check also keeps the token safe on the `security -i` command line.
		// Never echo the input: it may be a token pasted into the wrong prompt.
		if !strings.HasPrefix(token, prefix) || !tokenPattern.MatchString(token) {
			return "", fmt.Errorf("%s must start with %s and hold only letters, digits and dashes", strings.TrimSuffix(prompt, ": "), prefix)
		}
		return token, nil
	}
	bot, err := read("Bot token: ", "xoxb-")
	if err != nil {
		return err
	}
	app, err := read("App-level token: ", "xapp-")
	if err != nil {
		return err
	}
	refs := map[string]string{"botTokenRef": "stead-slack-bot:" + id, "appTokenRef": "stead-slack-app:" + id}
	ctx := context.Background()
	for field, token := range map[string]string{"botTokenRef": bot, "appTokenRef": app} {
		if err = storeKeychain(ctx, refs[field], id, token); err != nil {
			return err
		}
	}
	if err = saveSlackRefs(home, "keychain:"+refs["botTokenRef"], "keychain:"+refs["appTokenRef"]); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Stored Slack tokens for %s in the Keychain (%s, %s) and wrote the references to %s.\n", id, refs["botTokenRef"], refs["appTokenRef"], filepath.Join(home, "config.json"))
	if c.OwnerUserID == "" || c.WorkspaceID == "" {
		fmt.Fprintf(stdout, "Slack stays off for %s until its config.json has ownerUserId and workspaceId.\n", id)
	}
	fmt.Fprintln(stdout, "The agent connects to Slack the next time it starts.")
	return nil
}

func stty(tty io.Reader, mode string) error {
	cmd := exec.Command("/bin/stty", mode)
	cmd.Stdin = tty
	return cmd.Run()
}

// storeKeychain writes through `security -i` so the token travels on stdin, not
// argv. Interactive mode exits 0 even when a command fails, so the item is read
// back to confirm the write.
func storeKeychain(ctx context.Context, service, account, token string) error {
	cmd := exec.CommandContext(ctx, securityTool, "-i")
	cmd.Stdin = strings.NewReader(fmt.Sprintf("add-generic-password -U -a %s -s %s -w %s\n", account, service, token))
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Keychain write for %s failed", service)
	}
	if stored, err := resolveSecretRef(ctx, "keychain:"+service); err != nil || stored != token {
		return fmt.Errorf("Keychain write for %s could not be confirmed", service)
	}
	return nil
}

// saveSlackRefs sets slack.botTokenRef/appTokenRef in config.json and keeps every other field.
func saveSlackRefs(home, bot, app string) error {
	path := filepath.Join(home, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var raw map[string]json.RawMessage
	if err = json.Unmarshal(data, &raw); err != nil || raw == nil {
		return errors.New("invalid agent configuration")
	}
	slackBlock := map[string]any{}
	if existing, ok := raw["slack"]; ok {
		if err = json.Unmarshal(existing, &slackBlock); err != nil || slackBlock == nil {
			return errors.New("invalid agent configuration: slack")
		}
	}
	slackBlock["botTokenRef"], slackBlock["appTokenRef"] = bot, app
	if raw["slack"], err = json.Marshal(slackBlock); err != nil {
		return err
	}
	return writeConfig(path, raw)
}
