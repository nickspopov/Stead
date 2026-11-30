package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/hostfiles"
)

func fixturePNG(t *testing.T) []byte {
	t.Helper()
	im := image.NewRGBA(image.Rect(0, 0, 2, 2))
	im.Set(0, 0, color.RGBA{R: 255, A: 255})
	var b bytes.Buffer
	if e := png.Encode(&b, im); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestMCPImageContentAndStructuredResultPreserved(t *testing.T) {
	for _, structured := range []bool{false, true} {
		t.Run(map[bool]string{false: "image", true: "structured_and_image"}[structured], func(t *testing.T) {
			data := fixturePNG(t)
			s := fixtureServer()
			s.AddTool(&sdk.Tool{Name: "image_result", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *sdk.CallToolRequest) (*sdk.CallToolResult, error) {
				res := &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: "image caption"}, &sdk.ImageContent{MIMEType: "image/png", Data: data}}}
				if structured {
					res.StructuredContent = map[string]any{"value": 42}
				}
				return res, nil
			})
			ts := httpFixture(t, s)
			m, home := newManager(t)
			writeConfig(t, home, map[string]ServerConfig{"images": {Transport: "http", URL: ts.URL}})
			got, e := m.CallTool(context.Background(), "images", "image_result", nil)
			if e != nil {
				t.Fatal(e)
			}
			res, ok := got.(*CallResult)
			if !ok || len(res.Images) != 1 || len(res.Content) != 2 {
				t.Fatalf("media result lost: %#v", got)
			}
			if structured && res.StructuredContent.(map[string]any)["value"] != float64(42) {
				t.Fatal("structured content dropped")
			}
			raw, e := json.Marshal(got)
			if e != nil {
				t.Fatal(e)
			}
			if bytes.Contains(raw, []byte(base64.StdEncoding.EncodeToString(data))) || bytes.Contains(raw, []byte(`"data"`)) {
				t.Fatal("base64 leaked into result JSON")
			}
			if !strings.Contains(string(raw), "image caption") || !strings.Contains(string(raw), "imageIndex") {
				t.Fatalf("content metadata lost %s", raw)
			}
		})
	}
}
func TestMCPRejectsInvalidMediaWithoutRetry(t *testing.T) {
	for _, tc := range []struct {
		name, mime string
		data       []byte
		count      int
	}{{"wrong_mime", "image/jpeg", fixturePNG(t), 1}, {"invalid_image", "image/png", []byte("invalid"), 1}, {"oversized", "image/png", make([]byte, hostfiles.MaxImageBytes+1), 1}, {"too_many", "image/png", fixturePNG(t), 3}} {
		t.Run(tc.name, func(t *testing.T) {
			res := &sdk.CallToolResult{}
			for i := 0; i < tc.count; i++ {
				res.Content = append(res.Content, &sdk.ImageContent{MIMEType: tc.mime, Data: tc.data})
			}
			got, e := decodeCallResult(res, Credential{})
			if got != nil {
				t.Fatal("partial media result returned")
			}
			kind(t, e, "McpResultError")
			if !strings.Contains(e.Error(), "remote tool already ran") || !strings.Contains(e.Error(), "do not retry") {
				t.Fatal("missing uncertain write warning")
			}
		})
	}
}
func TestMCPEmbeddedImageDoesNotLeakBlob(t *testing.T) {
	data := fixturePNG(t)
	got, e := decodeCallResult(&sdk.CallToolResult{Content: []sdk.Content{&sdk.EmbeddedResource{Resource: &sdk.ResourceContents{URI: "image://fixture", MIMEType: "image/png", Blob: data}}}}, Credential{})
	if e != nil {
		t.Fatal(e)
	}
	res := got.(*CallResult)
	if len(res.Images) != 1 {
		t.Fatal("embedded image not extracted")
	}
	b, _ := json.Marshal(res)
	if bytes.Contains(b, []byte(`"blob"`)) {
		t.Fatal("blob escaped")
	}
}
