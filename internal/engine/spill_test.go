package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/kernel"
	mcpclient "github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/store"
)

func TestSpillBudgetBoundary(t *testing.T) {
	if checkSpillSize(spillRetentionBytes) != nil || checkSpillSize(spillRetentionBytes+1) == nil {
		t.Fatal("a single result must fit the spill budget")
	}
}

func TestMCPSpilledResultStillAttachesImages(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "large-image", Version: "1"}, &sdk.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	s.AddTool(&sdk.Tool{Name: "large_picture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: strings.Repeat("x", kernel.MaxHostBytes)}, &sdk.ImageContent{MIMEType: "image/png", Data: b.Bytes()}}}, nil
	})
	ts := httptest.NewServer(sdk.NewStreamableHTTPHandler(func(*http.Request) *sdk.Server { return s }, nil))
	t.Cleanup(ts.Close)
	home := t.TempDir()
	raw, _ := json.Marshal(mcpclient.Config{MCPServers: map[string]mcpclient.ServerConfig{"fixture": {Transport: "http", URL: ts.URL}}})
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	m := mcpclient.New(home)
	t.Cleanup(func() { _ = m.Close() })
	e := &Engine{MCP: m, Config: Config{BoardHome: home}}
	capture := &cellImages{vision: true}
	ctx := context.WithValue(context.Background(), cellImagesKey{}, capture)
	result, err := e.mcpCapability(ctx, "mcp.call_tool", json.RawMessage(`{"connection_id":"fixture","tool":"large_picture"}`))
	if err != nil {
		t.Fatal(err)
	}
	var spilled spilledResult
	if err := json.Unmarshal(result, &spilled); err != nil || spilled.ResultFile.Path == "" {
		t.Fatalf("not spilled: %s", result)
	}
	saved, err := os.ReadFile(spilled.ResultFile.Path)
	if err != nil || !strings.Contains(string(saved), `"imageIndex":0`) {
		t.Fatalf("saved result lacks image metadata: %v", err)
	}
	if images, err := capture.snapshot(); err != nil || len(images) == 0 {
		t.Fatalf("image not attached: %v", err)
	}
}

func TestOversizedKernelCheckpointIsSaved(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	e := &Engine{Store: db, Config: Config{BoardHome: t.TempDir()}}
	checkpoint := []byte(`{"version":1,"variables":{"big":"` + strings.Repeat("x", kernel.MaxHostBytes) + `"},"omitted":[]}`)
	if err := db.PutState(context.Background(), "kernel/c1", checkpoint); err != nil {
		t.Fatal(err)
	}
	result, err := e.capability(context.Background(), "c1", "kernel.checkpoint", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var spilled spilledResult
	if err := json.Unmarshal(result, &spilled); err != nil || spilled.ResultFile.Bytes != len(checkpoint) {
		t.Fatalf("checkpoint not spilled: %s", result)
	}
	if saved, err := os.ReadFile(spilled.ResultFile.Path); err != nil || !bytes.Equal(saved, checkpoint) {
		t.Fatalf("saved checkpoint differs: %v", err)
	}
}

func TestPruneSpillEvictsOnlyOldestSpillFiles(t *testing.T) {
	dir := t.TempDir()
	old, mid, kept := "spill-1000000000000000001-1.json", "spill-1000000000000000002-2.json", "spill-1000000000000000003-3.json"
	for _, name := range []string{"a-unrelated.json", old, mid, kept} {
		// Sparse files: sizes count toward retention without writing data.
		f, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(spillRetentionBytes / 2); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
	}
	if err := os.Mkdir(filepath.Join(dir, "empty"), 0o700); err != nil {
		t.Fatal(err)
	}
	pruneSpill(dir, old)
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	if want := strings.Join([]string{"a-unrelated.json", "empty", old, kept}, ","); strings.Join(names, ",") != want {
		t.Fatalf("retained %v, want %s", names, want)
	}
}

func TestSpillRejectsSymlinkedOrSharedDirectory(t *testing.T) {
	home := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(home, "spill")); err != nil {
		t.Fatal(err)
	}
	e := &Engine{Config: Config{BoardHome: home}}
	if _, err := e.spill([]byte(`{}`), ""); err == nil || !strings.Contains(err.Error(), "not a symlink") {
		t.Fatalf("symlinked spill dir accepted: %v", err)
	}
	if entries, _ := os.ReadDir(target); len(entries) != 0 {
		t.Fatal("wrote through symlink")
	}
	shared := t.TempDir()
	if err := os.Mkdir(filepath.Join(shared, "spill"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(shared, "spill"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.Config.BoardHome = shared
	if _, err := e.spill([]byte(`{}`), ""); err == nil || !strings.Contains(err.Error(), "private") {
		t.Fatalf("shared spill dir accepted: %v", err)
	}
}
