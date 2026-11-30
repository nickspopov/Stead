package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
)

// mp4Fixture is an ISO BMFF header (ftyp isom) followed by a unique marker.
func mp4Fixture(marker string) []byte {
	return append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), []byte(marker)...)
}

func TestCellPublishesArtifactsLinkedToItsStepOnly(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	png, _ := toolImageFixture(t, 0)
	marker := "ARTIFACT-MARKER-7f3c"
	mp4 := filepath.Join(dir, "screen.mp4")
	if err := os.WriteFile(mp4, mp4Fixture(marker), 0600); err != nil {
		t.Fatal(err)
	}
	text := filepath.Join(dir, "notes.txt")
	os.WriteFile(text, []byte("plain text"), 0600)
	link := filepath.Join(dir, "link.mp4")
	if err := os.Symlink(mp4, link); err != nil {
		t.Fatal(err)
	}
	publish := `import stead
a = stead.artifacts.publish(path=` + strconvQuote(png) + `)
b = stead.call("artifacts.publish", path=` + strconvQuote(mp4) + `, caption="demo")
print(a["mime"], b["mime"], b["caption"])`
	reject := `import stead
errors = []
for p in [` + strconvQuote("screen.mp4") + `, ` + strconvQuote(link) + `, ` + strconvQuote(dir) + `, ` + strconvQuote(text) + `, ` + strconvQuote(filepath.Join(dir, "missing.mp4")) + `]:
    try:
        stead.artifacts.publish(path=p)
    except Exception as exc:
        errors.append(str(exc))
print(len(errors))`
	var requests []provider.Request
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		requests = append(requests, r)
		switch len(requests) {
		case 1:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("pub", publish)}}, nil
		case 2:
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("bad", reject)}}, nil
		}
		return provider.Result{Text: "done"}, nil
	})
	e, id := reviewEngine(t, p)
	if _, err := e.Respond(ctx, id, "publish"); err != nil {
		t.Fatal(err)
	}
	messages, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]kernel.Result{}
	for _, m := range messages {
		if m.Role == "tool" {
			var r kernel.Result
			json.Unmarshal([]byte(m.Text), &r)
			results[m.ToolCallID] = r
		}
	}
	if got := results["pub"]; got.Error != "" || strings.TrimSpace(got.Stdout) != "image/png video/mp4 demo" {
		t.Fatalf("publish cell = %+v", got)
	}
	if got := results["bad"]; got.Error != "" || strings.TrimSpace(got.Stdout) != "5" {
		t.Fatalf("reject cell = %+v", got)
	}
	found, err := e.Store.ArtifactsForCalls(ctx, id, []string{"pub", "bad"})
	if err != nil {
		t.Fatal(err)
	}
	items := found["pub"]
	if len(found) != 1 || len(items) != 2 || items[0].MIME != "image/png" || items[1].MIME != "video/mp4" || items[1].Name != "screen.mp4" || items[1].Caption != "demo" {
		t.Fatalf("artifacts = %+v", found)
	}
	views, _, err := e.Store.MessagesAfter(ctx, id, 0, 50, 1024)
	if err != nil {
		t.Fatal(err)
	}
	run := ""
	for _, m := range views {
		if m.ToolCallID == "pub" && m.Role == "tool" {
			run = m.RunID
		}
	}
	for _, a := range items {
		if a.ConversationID != id || a.ToolCallID != "pub" || a.RunID == "" || a.RunID != run {
			t.Fatalf("artifact link = %+v, run %q", a, run)
		}
	}
	// Input, two steps of assistant text + call + result, final answer; no row for artifacts.
	if len(messages) != 8 {
		t.Fatalf("messages = %d", len(messages))
	}
	for _, m := range messages {
		if strings.Contains(m.Text, marker) || strings.Contains(m.Text, items[1].SHA256) || len(m.Images) != 0 {
			t.Fatalf("artifact leaked into history: %+v", m)
		}
	}
	for _, r := range requests {
		for _, m := range r.Messages {
			if bytes.Contains([]byte(m.Text), []byte(marker)) || strings.Contains(m.Text, items[0].SHA256) || len(m.Images) != 0 {
				t.Fatalf("artifact leaked into provider input: %+v", m)
			}
		}
	}
}
