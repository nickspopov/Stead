package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	mcpclient "github.com/nickspopov/stead/internal/mcp"
	"github.com/nickspopov/stead/internal/provider"
)

func mcpImageFixture(t *testing.T) (*mcpclient.Manager, []byte, *atomic.Int32) {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, im); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	count := &atomic.Int32{}
	s := sdk.NewServer(&sdk.Implementation{Name: "image-fixture", Version: "1"}, &sdk.ServerOptions{SupportedProtocolVersions: []string{"2025-11-25"}})
	s.AddTool(&sdk.Tool{Name: "picture", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
		count.Add(1)
		return &sdk.CallToolResult{StructuredContent: map[string]any{"value": 42}, Content: []sdk.Content{&sdk.TextContent{Text: "caption retained"}, &sdk.ImageContent{MIMEType: "image/png", Data: data}}}, nil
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
	return m, data, count
}
func TestMCPImageAdapterPreservesDataWithoutBase64Text(t *testing.T) {
	manager, data, count := mcpImageFixture(t)
	e := &Engine{MCP: manager}
	capture := &cellImages{vision: true}
	ctx := context.WithValue(context.Background(), cellImagesKey{}, capture)
	raw, err := e.mcpCapability(ctx, "mcp.call_tool", json.RawMessage(`{"connection_id":"fixture","tool":"picture"}`))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), base64.StdEncoding.EncodeToString(data)) || !strings.Contains(string(raw), "caption retained") || !strings.Contains(string(raw), `"value":42`) {
		t.Fatalf("unsafe or incomplete result %s", raw)
	}
	images, err := capture.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(images), base64.StdEncoding.EncodeToString(data)) {
		t.Fatal("native image capture missing bytes")
	}
	if count.Load() != 1 {
		t.Fatal("tool call retried")
	}
}
func TestMCPImageAttachmentErrorWarnsToolAlreadyRan(t *testing.T) {
	manager, _, count := mcpImageFixture(t)
	e := &Engine{MCP: manager}
	ctx := context.WithValue(context.Background(), cellImagesKey{}, &cellImages{vision: false})
	_, err := e.mcpCapability(ctx, "mcp.call_tool", json.RawMessage(`{"connection_id":"fixture","tool":"picture"}`))
	if err == nil || !strings.Contains(err.Error(), "remote tool already ran") || !strings.Contains(err.Error(), "do not retry") {
		t.Fatalf("unsafe error %v", err)
	}
	if count.Load() != 1 {
		t.Fatal("remote uncertain write retried")
	}
}
func TestMCPImageActualKernelNativeProviderInput(t *testing.T) {
	manager, data, count := mcpImageFixture(t)
	step := 0
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		step++
		if step == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("mcp-picture", `result = await stead.a.mcp.call_tool(connection_id="fixture", tool="picture"); print(result)`)}}, nil
		}
		found := false
		for _, m := range r.Messages {
			if strings.Contains(m.Text, base64.StdEncoding.EncodeToString(data)) {
				t.Fatal("raw base64 entered model text")
			}
			if len(m.Images) > 0 {
				var images []map[string]string
				if json.Unmarshal(m.Images, &images) != nil {
					t.Fatal("invalid provider image payload")
				}
				for _, im := range images {
					if im["mimeType"] == "image/png" && im["data"] == base64.StdEncoding.EncodeToString(data) {
						found = true
					}
				}
			}
		}
		if !found {
			t.Fatalf("MCP image never reached provider native input: %+v", r.Messages)
		}
		return provider.Result{Text: "image received"}, nil
	})
	e, id := reviewEngine(t, p)
	e.MCP = manager
	e.Models = []provider.Model{{Provider: "test", ID: "test", Input: []string{"text", "image"}}}
	if _, err := e.Respond(context.Background(), id, "get the fixture image"); err != nil {
		t.Fatal(err)
	}
	if count.Load() != 1 {
		t.Fatalf("tool calls %d", count.Load())
	}
}
