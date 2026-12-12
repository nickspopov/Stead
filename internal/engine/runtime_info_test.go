package engine

import (
	"context"
	"encoding/json"
	"github.com/nickspopov/stead/internal/provider"
	"runtime/debug"
	"strings"
	"testing"
)

func TestRuntimeFactsIdentifyActiveModelAndHost(t *testing.T) {
	e, id := modelHistoryEngine(t, reviewProvider(func(_ context.Context, req provider.Request) (provider.Result, error) {
		for _, want := range []string{"Model: openai-codex/gpt-6-astra", "not a sandbox", "runtime.info"} {
			if !strings.Contains(req.System, want) {
				t.Fatalf("missing runtime fact %q", want)
			}
		}
		return provider.Result{Text: "ok"}, nil
	}), "openai-codex", "gpt-6-astra")
	if _, err := e.Respond(context.Background(), id, "Which model? "); err != nil {
		t.Fatal(err)
	}
	raw, err := e.capability(context.Background(), id, "runtime.info", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var info RuntimeInfo
	if err = json.Unmarshal(raw, &info); err != nil {
		t.Fatal(err)
	}
	if info.Provider != "openai-codex" || info.Model != "gpt-6-astra" || info.WorkingDirectory == "" || info.OS == "" || info.Conversation != id {
		t.Fatalf("incomplete info: %+v", info)
	}
}

func TestBuildIdentityMarksDirtyAndOmitsUnknown(t *testing.T) {
	settings := []debug.BuildSetting{{Key: "vcs.revision", Value: "780b30c"}, {Key: "vcs.modified", Value: "true"}}
	for _, c := range []struct {
		info              *debug.BuildInfo
		ok                bool
		version, revision string
	}{
		{&debug.BuildInfo{Main: debug.Module{Version: "v0.22.0+dirty"}, Settings: settings}, true, "v0.22.0+dirty", "780b30c+dirty"},
		{&debug.BuildInfo{Main: debug.Module{Version: "v0.22.0"}, Settings: settings[:1]}, true, "v0.22.0", "780b30c"},
		{&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true, "", ""},
		{nil, false, "", ""},
	} {
		if version, revision := buildIdentity(c.info, c.ok); version != c.version || revision != c.revision {
			t.Fatalf("buildIdentity(%+v) = %q, %q; want %q, %q", c.info, version, revision, c.version, c.revision)
		}
	}
}
