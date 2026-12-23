package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/profiles"
)

func savedConfig(t *testing.T, home string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(home, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]any
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func TestSaveContextSizeChangesOnlyItsModel(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(`{"model":"a","unknown":[1],"contextWindows":{"p/a":600000,"p/b":5000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		key     string
		maximum int
		want    string
	}{
		{"p/a", 872000, `{"model":"a","unknown":[1],"contextWindows":{"p/b":5000},"contextMax":{"p/a":872000}}`},
		{"p/b", 0, `{"model":"a","unknown":[1],"contextMax":{"p/a":872000}}`},
		{"p/a", 0, `{"model":"a","unknown":[1]}`},
	} {
		if err := saveContextSize(home, step.key, step.maximum); err != nil {
			t.Fatal(err)
		}
		var want map[string]any
		if err := json.Unmarshal([]byte(step.want), &want); err != nil {
			t.Fatal(err)
		}
		if got := savedConfig(t, home); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %d: %v", step.key, step.maximum, got)
		}
	}
}

// Saving reads the sizes as a start does: null, any case of a key, and of two
// spellings the later one. So saving one model cannot bring back another's size.
func TestSaveContextSizeReadsWhatLoadingAccepts(t *testing.T) {
	for stored, want := range map[string]string{
		`{"contextMax":null,"ContextWindows":{"p/a":600000,"p/b":5000}}`:   `{"contextWindows":{"p/b":5000},"contextMax":{"p/a":872000}}`,
		`{"contextWindows":{"p/b":5000},"ContextWindows":null}`:            `{"contextMax":{"p/a":872000}}`,
		`{"contextWindows":{"p/b":5000},"ContextWindows":{"p/b":6000}}`:    `{"contextWindows":{"p/b":6000},"contextMax":{"p/a":872000}}`,
		`{"ContextMax":{"p/a":400000,"p/b":500000},"contextWindows":null}`: `{"contextMax":{"p/a":872000,"p/b":500000}}`,
	} {
		home := t.TempDir()
		if err := os.WriteFile(filepath.Join(home, "config.json"), []byte(stored), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := saveContextSize(home, "p/a", 872000); err != nil {
			t.Fatal(err)
		}
		var expected map[string]any
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatal(err)
		}
		if got := savedConfig(t, home); !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s: %v", stored, got)
		}
	}
}

// The size belongs to one agent of the host, is saved in its config.json and
// needs no restart; a hand-made size of another agent stays as it is.
func TestModelContextCommandChangesOneHostedAgent(t *testing.T) {
	root := hostRoot(t, map[string]config{"default": {Provider: "fake", Model: "echo", ContextWindows: map[string]int{"fake/echo": 250000}}, "kira": {Provider: "fake", Model: "echo"}})
	h, err := newHost(root)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() { errc <- h.run(ctx, cancel) }()
	waitProfiles(t, newAPIClient(t, root), errc, func(p map[string]localapi.Profile) bool {
		return p["default"].State == profileRunning && p["kira"].State == profileRunning
	})
	home := profiles.Home(root, "kira")
	command := func(home string, args ...string) (string, error) {
		var out bytes.Buffer
		err := modelCommandIO(ctx, append([]string{"context", "--home", home}, args...), &out, io.Discard)
		return out.String(), err
	}
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"echo"}, "fake/echo: 100k context\nSizes: standard 100k, maximum 400k\n"},
		{[]string{"fake/echo", "maximum"}, "fake/echo: 400k context\n"},
		{[]string{"echo", "--json"}, `{"provider":"fake","model":"echo","current":400000,"standard":100000,"maximum":400000}`},
	} {
		if out, err := command(home, step.args...); err != nil || !strings.HasPrefix(out, step.want) {
			t.Fatalf("%v: %v %s", step.args, err, out)
		}
	}
	if saved := savedConfig(t, home); !reflect.DeepEqual(saved["contextMax"], map[string]any{"fake/echo": 400000.0}) {
		t.Fatalf("saved %v", saved)
	}
	// Another agent's hand-made size does not show here, nor this agent's choice there.
	if out, err := command(profiles.Home(root, "default"), "echo"); err != nil || !strings.HasPrefix(out, "fake/echo: 250k context\nSizes: standard 100k, maximum 400k\n") {
		t.Fatalf("default agent: %v %s", err, out)
	}
	for home, want := range map[string]string{home: "  400k", profiles.Home(root, "default"): "  250k"} {
		var out bytes.Buffer
		if err := modelCommandIO(ctx, []string{"list", "--home", home}, &out, io.Discard); err != nil || !strings.Contains(out.String(), "fake/echo"+want) {
			t.Fatalf("model list: %v %s", err, out.String())
		}
	}
	for _, args := range [][]string{{}, {"missing"}, {"claude-cli/opus", "standard"}, {"echo", "huge"}, {"echo", "maximum", "more"}, {"echo", "--thinking", "low"}} {
		if out, err := command(home, args...); err == nil {
			t.Fatalf("accepted %v: %s", args, out)
		}
	}
	if out, err := command(home, "echo", "standard"); err != nil || !strings.HasPrefix(out, "fake/echo: 100k context\n") {
		t.Fatalf("%v %s", err, out)
	}
	if saved := savedConfig(t, home); saved["contextMax"] != nil {
		t.Fatalf("saved %v", saved)
	}
	cancel()
	<-errc
}
