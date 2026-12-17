package localapi

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// fixtureTypes maps every fixture file to the DTO it documents.
var fixtureTypes = map[string]func() any{
	"info":                    func() any { return new(Info) },
	"conversations":           func() any { return new(ConversationList) },
	"command_create":          func() any { return new(Command) },
	"command_input":           func() any { return new(Command) },
	"command_input_reply":     func() any { return new(Command) },
	"command_stop":            func() any { return new(Command) },
	"command_model_set":       func() any { return new(Command) },
	"receipt_create":          func() any { return new(Receipt) },
	"receipt_input":           func() any { return new(Receipt) },
	"receipt_input_duplicate": func() any { return new(Receipt) },
	"receipt_stop":            func() any { return new(Receipt) },
	"receipt_pending":         func() any { return new(Receipt) },
	"command_stop_slack":      func() any { return new(Command) },
	"error_read_only":         func() any { return new(Error) },
	"error_stale_target":      func() any { return new(Error) },
	"error_accepted":          func() any { return new(Error) },
	"snapshot":                func() any { return new(Snapshot) },
	"history":                 func() any { return new(HistoryPage) },
	"history_after":           func() any { return new(HistoryPage) },
	"chat":                    func() any { return new(ChatPage) },
	"chat_around":             func() any { return new(ChatPage) },
	"work":                    func() any { return new(WorkTree) },
	"jobs":                    func() any { return new(JobList) },
	"shells":                  func() any { return new(ShellList) },
	"shell_tail":              func() any { return new(ShellTail) },
	"kernel":                  func() any { return new(KernelSummary) },
	"timings":                 func() any { return new(Timings) },
	"run_events":              func() any { return new(RunEvents) },
	"memory_tree":             func() any { return new(MemoryListing) },
	"memory_file":             func() any { return new(MemoryFile) },
	"model":                   func() any { return new(ModelState) },
	"models":                  func() any { return new(ModelCatalog) },
	"events":                  func() any { return new([]Event) },
	"profiles":                func() any { return new(ProfileList) },
	"content":                 func() any { return new(ContentPage) },
	"runtime":                 func() any { return new(RuntimeReport) },
	"skills":                  func() any { return new(SkillList) },
	"skill_file":              func() any { return new(SkillFile) },
	"mcp_connections":         func() any { return new(MCPConnectionList) },
	"mcp_tools":               func() any { return new(MCPToolList) },
	"context":                 func() any { return new(ContextState) },
	"command_context_compact": func() any { return new(Command) },
}

var commandPayloads = map[string]func() any{
	CommandConversationCreate: func() any { return new(CreateConversationPayload) },
	CommandInputSubmit:        func() any { return new(InputPayload) },
	CommandConversationStop:   func() any { return new(StopPayload) },
	CommandModelSet:           func() any { return new(ModelSetPayload) },
	CommandContextCompact:     func() any { return new(CompactPayload) },
}

var eventPayloads = map[string]func() any{
	EventRunStarted:         func() any { return new(RunPayload) },
	EventRunFinished:        func() any { return new(RunPayload) },
	EventMessageAppended:    func() any { return new(MessagePayload) },
	EventToolStarted:        func() any { return new(ToolPayload) },
	EventToolFinished:       func() any { return new(ToolPayload) },
	EventChildChanged:       func() any { return new(ChildPayload) },
	EventJobOccurred:        func() any { return new(JobPayload) },
	EventShellChanged:       func() any { return new(ShellPayload) },
	EventMemoryCommitted:    func() any { return new(MemoryPayload) },
	EventSnapshotInvalidate: func() any { return new(InvalidatePayload) },
	EventResync:             func() any { return new(ResyncPayload) },
	EventResidentReply:      func() any { return new(ResidentReplyPayload) },
	EventResidentChanged:    func() any { return new(ResidentChangedPayload) },
	EventProfileChanged:     func() any { return new(Profile) },
}

// roundTrip decodes strictly into target and checks that re-encoding yields
// the same JSON value, so fixtures and tags cannot drift apart.
func roundTrip(t *testing.T, name string, raw []byte, target any) {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		t.Fatalf("%s: decode: %v", name, err)
	}
	encoded, err := json.Marshal(target)
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	var want, got any
	if err = json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(want, got) {
		t.Fatalf("%s: round trip changed JSON\nfixture: %s\nencoded: %s", name, raw, encoded)
	}
}

func TestFixturesRoundTrip(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("fixtures", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	seen := []string{}
	for _, path := range paths {
		name := strings.TrimSuffix(filepath.Base(path), ".json")
		newTarget, ok := fixtureTypes[name]
		if !ok {
			t.Errorf("fixture %s has no DTO mapping", name)
			continue
		}
		seen = append(seen, name)
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		target := newTarget()
		roundTrip(t, name, raw, target)
		switch value := target.(type) {
		case *Command:
			newPayload, ok := commandPayloads[value.Type]
			if !ok {
				t.Fatalf("%s: unknown command type %q", name, value.Type)
			}
			roundTrip(t, name+" payload", value.Payload, newPayload())
		case *[]Event:
			for _, event := range *value {
				newPayload, ok := eventPayloads[event.Kind]
				if !ok {
					t.Fatalf("%s: unknown event kind %q", name, event.Kind)
				}
				roundTrip(t, name+" "+event.Kind, event.Payload, newPayload())
			}
		}
	}
	want := make([]string, 0, len(fixtureTypes))
	for name := range fixtureTypes {
		want = append(want, name)
	}
	sort.Strings(want)
	sort.Strings(seen)
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("fixtures %v, want %v", seen, want)
	}
}

// Every event kind and command type has a fixture example.
func TestFixturesCoverKinds(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("fixtures", "events.json"))
	if err != nil {
		t.Fatal(err)
	}
	var events []Event
	if err = json.Unmarshal(raw, &events); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, event := range events {
		kinds[event.Kind] = true
	}
	for kind := range eventPayloads {
		if !kinds[kind] {
			t.Errorf("no fixture event of kind %s", kind)
		}
	}
	types := map[string]bool{}
	for name := range fixtureTypes {
		if !strings.HasPrefix(name, "command_") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join("fixtures", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var command Command
		if err = json.Unmarshal(raw, &command); err != nil {
			t.Fatal(err)
		}
		types[command.Type] = true
	}
	for kind := range commandPayloads {
		if !types[kind] {
			t.Errorf("no fixture command of type %s", kind)
		}
	}
}
