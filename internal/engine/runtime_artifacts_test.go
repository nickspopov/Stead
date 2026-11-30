package engine

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/slack"
)

func TestRuntimeArtifactDirectoryFromTransport(t *testing.T) {
	for _, configured := range []bool{false, true} {
		t.Run(map[bool]string{false: "absent", true: "populated"}[configured], func(t *testing.T) {
			ctx := context.Background()
			e := taskEngine(t)
			want := ""
			if configured {
				// Relative explicit transport config must be advertised as absolute,
				// independently of the root/child working directory.
				relative, err := filepath.Rel(mustWorkingDirectory(t), t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				transport, err := slack.New(slack.Config{BotToken: "fixture", AppToken: "fixture", OwnerUserID: "U", WorkspaceID: "T", DBPath: filepath.Join(t.TempDir(), "slack.sqlite"), ArtifactDir: relative}, e)
				if err != nil {
					t.Fatal(err)
				}
				defer transport.Close()
				want, err = filepath.Abs(relative)
				if err != nil {
					t.Fatal(err)
				}
				e.Config.ArtifactDirectory = transport.ArtifactDir()
				if e.Config.ArtifactDirectory != want {
					t.Fatalf("transport directory %q want %q", e.Config.ArtifactDirectory, want)
				}
			}
			if err := e.ConfigureSessions(); err != nil {
				t.Fatal(err)
			}
			parent, err := e.Sessions.Create(ctx, sessions.CreateOptions{Name: "parent", CWD: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			child, err := e.Tasks.Spawn(ctx, parent.ID, "child", "synthetic")
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{parent.ID, child.ID} {
				raw, err := e.capability(ctx, id, "runtime.info", json.RawMessage(`{}`))
				if err != nil {
					t.Fatal(err)
				}
				var info map[string]any
				if err := json.Unmarshal(raw, &info); err != nil {
					t.Fatal(err)
				}
				got, exists := info["artifactDirectory"]
				if exists != configured || (configured && got != want) {
					t.Fatalf("artifactDirectory=%v present=%v want=%q", got, exists, want)
				}
				if configured && got == info["workingDirectory"] {
					t.Fatal("staging directory replaced with agent cwd")
				}
			}
		})
	}
}

func TestFileStagingCapabilityMetadata(t *testing.T) {
	e := taskEngine(t)
	for method, wants := range map[string][]string{
		"files.send":   {"regular file", "<=32MiB", "inside", "runtime.info", "artifactDirectory", "bytes unchanged until delivery", "queued is not delivered"},
		"runtime.info": {"optional", "absolute artifactDirectory"},
	} {
		args, _ := json.Marshal(map[string]string{"method": method})
		raw, err := e.capability(context.Background(), "", "capabilities.describe", args)
		if err != nil {
			t.Fatal(err)
		}
		var metadata Capability
		if err := json.Unmarshal(raw, &metadata); err != nil {
			t.Fatal(err)
		}
		for _, want := range wants {
			if !strings.Contains(metadata.Description, want) {
				t.Fatalf("%s missing %q: %s", method, want, metadata.Description)
			}
		}
		if method == "files.send" && !strings.Contains(metadata.Arguments["path"], "artifactDirectory") {
			t.Fatal("path missing staging hint")
		}
	}
}

func mustWorkingDirectory(t *testing.T) string {
	t.Helper()
	directory, err := filepath.Abs(".")
	if err != nil {
		t.Fatal(err)
	}
	return directory
}
