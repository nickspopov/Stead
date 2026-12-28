package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/service"
	"github.com/nickspopov/stead/internal/store"
)

const modelUsage = `Usage:
  stead model [show] [--conversation ID]         show the home default or one conversation
  stead model list                                list the model catalog
  stead model set MODEL [--thinking LEVEL] [--conversation ID]
  stead model context MODEL [standard|maximum]    show or choose the context size

MODEL is provider/model or a model ID that matches exactly one catalog entry.
Without --conversation, set changes the home default (config.json). With a
running daemon it applies from the next run of every conversation without its
own model, without a restart; otherwise at the next runtime start.
With --conversation: that conversation from its next run.
Omitted --thinking keeps the current level; --thinking "" clears the home
default (stopped runtime only).
context needs a running agent. The size is for all conversations of the agent
with this model, from their next run; the provider publishes the maximum.
Flags: --home PATH (default $STEAD_HOME or ~/.stead/agents/default), --json.`

// defaultLiveApplies explains a live default change; desktop-created
// conversations store their own model at creation.
const defaultLiveApplies = "from the next run of Slack and other conversations without their own model, and for new conversations; saved to config.json. Conversations with their own stored model (every desktop- or TUI-created one) keep it: use --conversation ID or the model picker."

type modelSelection struct {
	Scope    string `json:"scope"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Thinking string `json:"thinking,omitempty"`
	Applies  string `json:"applies"`
}

func (s modelSelection) String() string {
	text := s.Provider + "/" + s.Model
	if s.Thinking != "" {
		text += " (thinking " + s.Thinking + ")"
	}
	return text
}

func modelCommand(args []string) error {
	return modelCommandIO(context.Background(), args, os.Stdout, os.Stderr)
}

// modelCommandIO goes through the daemon's local API when it runs; otherwise
// it validates against the pinned catalog without credentials and needs an
// idle home for changes and conversation reads.
func modelCommandIO(ctx context.Context, args []string, out, diagnostic io.Writer) error {
	command := "show"
	if len(args) > 0 && args[0] == "help" {
		args[0] = "--help"
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		command, args = args[0], args[1:]
	}
	if command != "show" && command != "set" && command != "list" && command != "context" {
		return fmt.Errorf("unknown model command %q; see stead model --help", command)
	}
	flags := flag.NewFlagSet("model "+command, flag.ContinueOnError)
	flags.SetOutput(diagnostic)
	flags.Usage = func() { fmt.Fprintln(diagnostic, modelUsage) }
	home := flags.String("home", defaultHome(), "agent home")
	conversation := flags.String("conversation", "", "exact existing conversation ID")
	thinking := flags.String("thinking", "", "reasoning level supported by the model (set only)")
	asJSON := flags.Bool("json", false, "print JSON")
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil
			}
			return err
		}
		if flags.NArg() == 0 {
			break
		}
		positional, args = append(positional, flags.Arg(0)), flags.Args()[1:]
	}
	thinkingSet, conversationSet := false, false
	flags.Visit(func(f *flag.Flag) {
		thinkingSet = thinkingSet || f.Name == "thinking"
		conversationSet = conversationSet || f.Name == "conversation"
	})
	if conversationSet && strings.TrimSpace(*conversation) == "" {
		return errors.New("--conversation is empty; omit it to use the home default")
	}
	if command == "context" {
		if len(positional) == 0 || len(positional) > 2 || thinkingSet || conversationSet {
			return errors.New(modelUsage)
		}
	}
	set := command == "set"
	if command != "context" && (set != (len(positional) == 1) || len(positional) > 1 || (!set && thinkingSet) || (command == "list" && *conversation != "")) {
		return errors.New(modelUsage)
	}
	selector := ""
	if set {
		selector = positional[0]
	}
	absolute, err := filepath.Abs(*home)
	if err != nil {
		return err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return fmt.Errorf("agent home %s is not initialized", *home)
	}
	if command == "context" {
		return contextCommand(ctx, absolute, positional, *asJSON, out)
	}
	show := func(selected modelSelection) error {
		if *asJSON {
			return json.NewEncoder(out).Encode(selected)
		}
		label := "Default model"
		if selected.Scope == "conversation" {
			label = "Conversation model"
		}
		_, err := fmt.Fprintf(out, "%s: %s\nApplies: %s\n", label, selected, selected.Applies)
		return err
	}
	if client, _, err := profileAPI(ctx, absolute); err == nil {
		defer client.Close()
		if info, err := liveInfo(ctx, client, absolute); err == nil {
			if set && thinkingSet && *thinking == "" {
				return errors.New(`--thinking "" (clear the level) needs a stopped runtime`)
			}
			return liveModel(ctx, client, info, absolute, command, *conversation, selector, *thinking, *asJSON, out, show)
		}
	}
	return offlineModel(ctx, absolute, command, *conversation, selector, *thinking, thinkingSet, *asJSON, out, show)
}

// contextCommand shows or, with a second argument, sets a model's context size.
func contextCommand(ctx context.Context, home string, args []string, asJSON bool, out io.Writer) error {
	client, _, err := profileAPI(ctx, home)
	if err != nil {
		return fmt.Errorf("stead model context needs a running agent: %w", err)
	}
	defer client.Close()
	sizes, err := client.ContextSizes(ctx, true)
	if err != nil {
		return err
	}
	var size localapi.ContextSize
	for _, m := range sizes.Models {
		if args[0] == m.Provider+"/"+m.Model || args[0] == m.Model {
			if size.Model != "" {
				return errors.New("ambiguous model ID; use provider/model")
			}
			size = m
		}
	}
	if size.Model == "" {
		return fmt.Errorf("Stead sets no context size for %q; see stead model list (claude-cli and agy keep their own context)", args[0])
	}
	if len(args) == 2 {
		if sizes, err = client.SetContextSize(ctx, size.Provider, size.Model, args[1]); err != nil {
			return err
		}
		for _, m := range sizes.Models {
			if m.Provider == size.Provider && m.Model == size.Model {
				size = m
			}
		}
	}
	if asJSON {
		return json.NewEncoder(out).Encode(size)
	}
	fmt.Fprintf(out, "%s/%s: %s context\n", size.Provider, size.Model, provider.SizeLabel(size.Current))
	if size.Maximum == 0 {
		_, err = fmt.Fprintln(out, "No other size is known for this model.")
		return err
	}
	fmt.Fprintf(out, "Sizes: standard %s, maximum %s\n", provider.SizeLabel(size.Standard), provider.SizeLabel(size.Maximum))
	fmt.Fprintln(out, "Applies: all conversations of this agent with this model, from the next run")
	if size.PriceNote != "" {
		fmt.Fprintln(out, size.PriceNote)
	}
	return nil
}

func liveModel(ctx context.Context, client *localclient.Client, info localapi.Info, home, command, conversation, selector, thinking string, asJSON bool, out io.Writer, show func(modelSelection) error) error {
	if command == "list" {
		catalog, err := client.Models(ctx)
		if err != nil {
			return err
		}
		sizes, err := client.ContextSizes(ctx, false)
		if err != nil {
			return err
		}
		for i, m := range catalog.Models {
			for _, size := range sizes.Models {
				if m.Provider == size.Provider && m.ID == size.Model {
					catalog.Models[i].ContextWindow = size.Current
				}
			}
		}
		return printCatalog(out, catalog.Models, info.DefaultModel, asJSON)
	}
	if command == "set" {
		var err error
		if conversation == "" {
			_, err = client.SetDefaultModel(ctx, requestID("cli-model"), "", selector, thinking)
		} else {
			_, err = client.SetModel(ctx, requestID("cli-model"), conversation, "", selector, thinking)
		}
		if err != nil {
			return err
		}
	}
	if conversation != "" {
		state, err := client.Model(ctx, conversation)
		if err != nil {
			return err
		}
		e := state.Effective
		return show(modelSelection{"conversation", e.Provider, e.Model, e.Thinking, "next run of this conversation"})
	}
	if command == "set" {
		var err error
		if info, err = liveInfo(ctx, client, home); err != nil {
			return err
		}
	}
	d := info.DefaultModel
	return show(modelSelection{"default", d.Provider, d.Model, d.Thinking, defaultLiveApplies})
}

func offlineModel(ctx context.Context, home, command, conversation, selector, thinking string, thinkingSet, asJSON bool, out io.Writer, show func(modelSelection) error) error {
	set := command == "set"
	if set || conversation != "" {
		owner, err := service.Acquire(home)
		if err != nil {
			if errors.Is(err, service.ErrOwned) {
				return errors.New("the runtime owns this home but its local API is not reachable; stead model set and --conversation need a reachable daemon or an idle home (stead stop)")
			}
			return err
		}
		defer owner.Close()
	}
	path := filepath.Join(home, "config.json")
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("agent home %s is not initialized (no config.json)", home)
	}
	var c config
	if json.Unmarshal(data, &c) != nil {
		return errors.New("invalid home configuration")
	}
	if err = applyInstallation(home, &c); err != nil {
		return err
	}
	bridge, _, err := providers(c, "", providerEnvironment())
	if err != nil {
		return err
	}
	if command == "list" {
		models, err := bridge.Models(ctx)
		if err != nil {
			return err
		}
		catalog := make([]localapi.CatalogModel, 0, len(models))
		for _, m := range provider.NewContextSizes(c.ContextWindows, c.ContextMax, models, nil).Apply(models) {
			catalog = append(catalog, localapi.CatalogModel{Provider: m.Provider, ID: m.ID, Name: m.Name, ContextWindow: m.ContextWindow, Input: m.Input, Reasoning: m.Reasoning, ThinkingLevels: provider.ThinkingLevels(m)})
		}
		return printCatalog(out, catalog, localapi.ModelSelection{Provider: c.Provider, Model: c.Model, Thinking: c.Thinking}, asJSON)
	}
	if conversation == "" {
		if set {
			if !thinkingSet {
				thinking = c.Thinking
			}
			if c.Provider, c.Model, err = bridge.ResolveModel(ctx, selector); err != nil {
				return err
			}
			if err = bridge.ValidateModel(ctx, c.Provider, c.Model, thinking); err != nil {
				return err
			}
			c.Thinking = thinking
			if err = saveModelDefault(home, c.Provider, c.Model, c.Thinking); err != nil {
				return err
			}
		}
		return show(modelSelection{"default", c.Provider, c.Model, c.Thinking, "next runtime start"})
	}
	statePath := filepath.Join(home, "state.sqlite")
	info, err := os.Lstat(statePath)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("model --conversation requires an existing regular state.sqlite")
	}
	db, err := store.Open(statePath)
	if err != nil {
		return err
	}
	defer db.Close()
	runtime := &engine.Engine{Store: db, ResolveModel: bridge.ResolveModel, ValidateModel: bridge.ValidateModel, Config: engine.Config{Provider: c.Provider, Model: c.Model, Thinking: c.Thinking}}
	if err = runtime.ConfigureSessions(); err != nil {
		return err
	}
	ids, err := db.ListConversations(ctx)
	if err != nil {
		return err
	}
	if !slices.Contains(ids, conversation) {
		return errors.New("conversation not found in this home")
	}
	if set {
		if err = runtime.SetConversationModel(ctx, conversation, "", selector, thinking); err != nil {
			return err
		}
	}
	selected := modelSelection{Scope: "conversation", Applies: "next run"}
	if selected.Provider, selected.Model, selected.Thinking, err = runtime.ConversationModel(ctx, conversation); err != nil {
		return err
	}
	return show(selected)
}

func printCatalog(out io.Writer, models []localapi.CatalogModel, current localapi.ModelSelection, asJSON bool) error {
	if asJSON {
		return json.NewEncoder(out).Encode(localapi.ModelCatalog{Models: models})
	}
	for _, m := range models {
		mark := " "
		if m.Provider == current.Provider && m.ID == current.Model {
			mark = "*"
		}
		line := fmt.Sprintf("%s %s/%s", mark, m.Provider, m.ID)
		if m.ContextWindow > 0 {
			line += fmt.Sprintf("  %dk", m.ContextWindow/1000)
		}
		if len(m.ThinkingLevels) > 0 {
			line += "  thinking: " + strings.Join(m.ThinkingLevels, ",")
		}
		fmt.Fprintln(out, line)
	}
	_, err := fmt.Fprintln(out, "* home default")
	return err
}

func requestID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}

// saveModelDefault rewrites only provider, model and thinking of config.json.
func saveModelDefault(home, provider, model, thinking string) error {
	path, _, raw, err := readRawConfig(home)
	if err != nil {
		return err
	}
	for key, value := range map[string]string{"provider": provider, "model": model, "thinking": thinking} {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		raw[key] = encoded
	}
	if thinking == "" {
		delete(raw, "thinking")
	}
	return writeConfig(path, raw)
}

// saveContextSize stores a chosen maximum context size for key ("provider/model"),
// or with 0 the standard one, in config.json; both drop a hand-made size.
func saveContextSize(home, key string, maximum int) error {
	path, data, raw, err := readRawConfig(home)
	if err != nil {
		return err
	}
	// Read as at start: that ignores the case of a key and lets a later spelling win.
	var c config
	if err = json.Unmarshal(data, &c); err != nil {
		return errors.New("invalid home configuration")
	}
	for field := range raw {
		if strings.EqualFold(field, "contextWindows") || strings.EqualFold(field, "contextMax") {
			delete(raw, field)
		}
	}
	delete(c.ContextWindows, key)
	delete(c.ContextMax, key)
	if maximum > 0 {
		if c.ContextMax == nil {
			c.ContextMax = map[string]int{}
		}
		c.ContextMax[key] = maximum
	}
	for name, sizes := range map[string]map[string]int{"contextWindows": c.ContextWindows, "contextMax": c.ContextMax} {
		if len(sizes) == 0 {
			continue
		}
		if raw[name], err = json.Marshal(sizes); err != nil {
			return err
		}
	}
	return writeConfig(path, raw)
}

func readRawConfig(home string) (path string, data []byte, raw map[string]json.RawMessage, err error) {
	path = filepath.Join(home, "config.json")
	data, err = os.ReadFile(path)
	if err != nil {
		return "", nil, nil, err
	}
	if err = json.Unmarshal(data, &raw); err != nil || raw == nil {
		return "", nil, nil, errors.New("invalid home configuration")
	}
	return path, data, raw, nil
}

// writeConfig atomically replaces config.json with raw.
func writeConfig(path string, raw map[string]json.RawMessage) error {
	data, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(path), ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(temporary.Name())
	if _, err = temporary.Write(append(data, '\n')); err == nil {
		err = temporary.Sync()
	}
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err = os.Rename(temporary.Name(), path); err != nil {
		return err
	}
	// The rename committed the value; a failed directory sync must not make
	// the caller treat it as unsaved.
	if directory, err := os.Open(filepath.Dir(path)); err == nil {
		directory.Sync()
		directory.Close()
	}
	return nil
}
