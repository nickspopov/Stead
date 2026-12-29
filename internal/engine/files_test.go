package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/memory"
	"github.com/nickspopov/stead/internal/provider"
)

func toolImageFixture(t *testing.T, size int) (string, []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	if size > len(data) {
		data = append(data, make([]byte, size-len(data))...)
	}
	path := filepath.Join(t.TempDir(), "image.png")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path, data
}
func toolImageContext(c *cellImages) context.Context {
	return context.WithValue(context.Background(), cellImagesKey{}, c)
}
func toolImageArgs(paths ...string) json.RawMessage {
	data, _ := json.Marshal(map[string]any{"paths": paths})
	return data
}
func toolImageCatalog() []provider.Model {
	return []provider.Model{{Provider: "test", ID: "test", Name: "vision test", ContextWindow: 30_000_000, Input: []string{"text", "image"}}}
}
func TestCellImagesRepeatedCallsAndFailedBatchAreAtomic(t *testing.T) {
	path, _ := toolImageFixture(t, 0)
	e := &Engine{Models: toolImageCatalog()}
	capture := e.newCellImages(Config{Provider: "test", Model: "test"})
	ctx := toolImageContext(capture)
	first, err := e.fileCapability(ctx, "images.attach", toolImageArgs(path))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(first, []byte(`"data"`)) || len(first) > 2048 {
		t.Fatal("image bytes entered RPC result")
	}
	if _, err = e.fileCapability(ctx, "images.attach", toolImageArgs(path, path)); err == nil {
		t.Fatal("more than two images across repeated calls accepted")
	}
	if len(capture.images) != 1 {
		t.Fatal("rejected batch changed capture")
	}
	if _, err = e.fileCapability(ctx, "images.attach", toolImageArgs(path, filepath.Join(t.TempDir(), "missing"))); err == nil {
		t.Fatal("invalid image batch accepted")
	}
	if len(capture.images) != 1 {
		t.Fatal("invalid batch left partial attachment")
	}
	if _, err = e.fileCapability(ctx, "images.attach", toolImageArgs(path)); err != nil {
		t.Fatal(err)
	}
	raw, err := capture.snapshot()
	if err != nil {
		t.Fatal(err)
	}
	var images []map[string]string
	if err = json.Unmarshal(raw, &images); err != nil || len(images) != 2 {
		t.Fatalf("snapshot: %s %v", raw, err)
	}
	if _, err = e.fileCapability(ctx, "images.attach", toolImageArgs(path)); err == nil {
		t.Fatal("closed capture accepted late async attachment")
	}
}
func TestCellImageVisionAndEncodedValidation(t *testing.T) {
	_, data := toolImageFixture(t, 0)
	encoded := base64.StdEncoding.EncodeToString(data)
	tests := []struct {
		name, mime, data string
		vision           bool
	}{
		{"no vision", "image/png", encoded, false},
		{"bad base64", "image/png", "??", true},
		{"MIME mismatch", "image/jpeg", encoded, true},
		{"corrupt", "image/png", base64.StdEncoding.EncodeToString(data[:len(data)-15]), true},
		{"oversize", "image/png", strings.Repeat("A", base64.StdEncoding.EncodedLen(hostfiles.MaxImageBytes)+4), true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			c := &cellImages{vision: test.vision}
			err := captureEncodedImages(toolImageContext(c), []map[string]string{{"mimeType": test.mime, "data": test.data}})
			if err == nil || len(c.images) != 0 || c.bytes != 0 {
				t.Fatalf("invalid image admitted: %v", err)
			}
		})
	}
	if err := captureEncodedImages(context.Background(), []map[string]string{{"mimeType": "image/png", "data": encoded}}); err == nil {
		t.Fatal("attachment outside active cell accepted")
	}
}
func TestCellImageConcurrentCountAndSnapshot(t *testing.T) {
	_, data := toolImageFixture(t, 0)
	item := map[string]string{"mimeType": "image/png", "data": base64.StdEncoding.EncodeToString(data)}
	c := &cellImages{vision: true}
	ctx := toolImageContext(c)
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); errs <- captureEncodedImages(ctx, []map[string]string{item}) }()
	}
	wg.Wait()
	close(errs)
	success := 0
	for err := range errs {
		if err == nil {
			success++
		}
	}
	raw, err := c.snapshot()
	if err != nil || success != 2 {
		t.Fatalf("concurrent admission: successes=%d err=%v snapshot=%s", success, err, raw)
	}
	if err = captureEncodedImages(ctx, []map[string]string{item}); err == nil {
		t.Fatal("sealed snapshot accepted attachment")
	}
}

func TestKernelImagesReachProviderAndSurviveReplayAndContext(t *testing.T) {
	// Encoded image is larger than the kernel's entire frame budget. Only paths
	// and metadata cross its RPC; native bytes stay between Go/store/provider.
	path, data := toolImageFixture(t, 3<<20)
	ctx := context.Background()
	calls := 0
	var imageRow provider.Message
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("attach", `import stead; print(stead.attach_image(`+strconvQuote(path)+`))`)}}, nil
		}
		for _, m := range r.Messages {
			if m.Role == "tool" && m.ToolCallID == "attach" {
				imageRow = m
			}
		}
		if len(imageRow.Images) == 0 {
			t.Fatal("native tool image missing from provider request")
		}
		var images []map[string]string
		if err := json.Unmarshal(imageRow.Images, &images); err != nil || len(images) != 1 {
			t.Fatalf("images: %s %v", imageRow.Images, err)
		}
		decoded, err := base64.StdEncoding.DecodeString(images[0]["data"])
		if err != nil || !bytes.Equal(decoded, data) {
			t.Fatal("native image bytes changed")
		}
		var output kernel.Result
		if err = json.Unmarshal([]byte(imageRow.Text), &output); err != nil || output.Error != "" || strings.Contains(imageRow.Text, images[0]["data"]) {
			t.Fatalf("metadata RPC failed or leaked bytes: %s %v", imageRow.Text, err)
		}
		return provider.Result{Text: "image seen"}, nil
	})
	e, id := reviewEngine(t, p)
	e.Models = toolImageCatalog()
	mem, err := memory.Open(filepath.Join(t.TempDir(), "memory"))
	if err != nil {
		t.Fatal(err)
	}
	if err = mem.Init(ctx); err != nil {
		t.Fatal(err)
	}
	e.Memory = mem
	if err = e.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	if _, err = e.Respond(ctx, id, "inspect image"); err != nil {
		t.Fatal(err)
	}
	saved, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var durable json.RawMessage
	for _, m := range saved {
		if m.ToolCallID == "attach" && m.Role == "tool" {
			durable = append(json.RawMessage(nil), m.Images...)
		}
	}
	if !bytes.Equal(durable, imageRow.Images) {
		t.Fatal("canonical store lost image bytes")
	}
	inspection, err := e.Context.Inspect(ctx, id, "base")
	if err != nil {
		t.Fatal(err)
	}
	if inspection.Current.Budget.ImageTokens <= 0 || inspection.Current.Budget.EstimatedInputTokens >= len(durable) {
		t.Fatal("context must estimate visual tokens separately from encoded image bytes")
	}
	if err = e.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := &Engine{Store: e.Store, Provider: p, Config: e.Config, Models: e.Models, Memory: mem}
	defer restarted.Close()
	if err = restarted.ConfigureContext(); err != nil {
		t.Fatal(err)
	}
	if _, err = restarted.Respond(ctx, id, "continue"); err != nil {
		t.Fatal(err)
	}
	if calls != 3 {
		t.Fatalf("image cell replayed after restart: %d calls", calls)
	}
	// Explicit compaction may summarize the old image group but must preserve the
	// canonical original bytes for recall, rather than deleting or rewriting them.
	if _, err = restarted.Context.Compact(ctx, id, "base"); err != nil {
		t.Fatal(err)
	}
	after, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range after {
		if m.ToolCallID == "attach" && m.Role == "tool" && !bytes.Equal(m.Images, durable) {
			t.Fatal("compaction changed source images")
		}
	}
}

func TestKernelRejectedImagesDoNotReportPhantomSuccess(t *testing.T) {
	path, _ := toolImageFixture(t, 0)
	cases := []struct {
		name, code string
		vision     bool
		want       int
	}{
		{"invalid batch", `import stead; print(stead.attach_image(` + strconvQuote(path) + `,` + strconvQuote(path+"missing") + `))`, true, 0},
		{"text model", `import stead; print(stead.attach_image(` + strconvQuote(path) + `))`, false, 0},
		{"third repeated attachment", `import stead; stead.attach_image(` + strconvQuote(path) + `); stead.attach_image(` + strconvQuote(path) + `); stead.attach_image(` + strconvQuote(path) + `)`, true, 2},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			calls := 0
			p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
				calls++
				if calls == 1 {
					return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("bad-images", test.code)}}, nil
				}
				last := r.Messages[len(r.Messages)-1]
				var output kernel.Result
				if err := json.Unmarshal([]byte(last.Text), &output); err != nil || output.Error == "" {
					t.Fatalf("missing visible attachment failure: %s %v", last.Text, err)
				}
				var images []map[string]string
				if len(last.Images) > 0 {
					if err := json.Unmarshal(last.Images, &images); err != nil {
						t.Fatal(err)
					}
				}
				if len(images) != test.want {
					t.Fatalf("phantom/partial batch images=%d wanted=%d", len(images), test.want)
				}
				return provider.Result{Text: "attachment failed visibly"}, nil
			})
			e, id := reviewEngine(t, p)
			if test.vision {
				e.Models = toolImageCatalog()
			} else {
				e.Models = []provider.Model{{Provider: "test", ID: "test", Input: []string{"text"}}}
			}
			if _, err := e.Respond(context.Background(), id, "attach"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCellImageSizeLimitsAcrossRepeatedCalls(t *testing.T) {
	path, data := toolImageFixture(t, hostfiles.MaxImageBytes)
	capture := &cellImages{vision: true}
	ctx := toolImageContext(capture)
	e := &Engine{}
	for i := 0; i < 2; i++ {
		response, err := e.fileCapability(ctx, "images.attach", toolImageArgs(path))
		if err != nil || len(response) > 2048 {
			t.Fatalf("valid maximum image RPC: %d bytes, err=%v", len(response), err)
		}
	}
	if capture.bytes != hostfiles.MaxImagesBytes {
		t.Fatalf("per-cell aggregate accounting = %d", capture.bytes)
	}
	tooLarge := filepath.Join(t.TempDir(), "too-large.png")
	if err := os.WriteFile(tooLarge, append(data, 0), 0600); err != nil {
		t.Fatal(err)
	}
	fresh := &cellImages{vision: true}
	if _, err := e.fileCapability(toolImageContext(fresh), "images.attach", toolImageArgs(path, tooLarge)); err == nil || len(fresh.images) != 0 || fresh.bytes != 0 {
		t.Fatalf("oversized second image left a partial attachment: %v", err)
	}
}

func TestFileReadRPCPaginationPreservesEscapedUTF8Lines(t *testing.T) {
	line := strings.Repeat("é\t<>&", 1200) + "\n"
	path := filepath.Join(t.TempDir(), "long-lines.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 100)), 0600); err != nil {
		t.Fatal(err)
	}
	e := &Engine{}
	offset, total := 0, 0
	for offset < 100 {
		args, _ := json.Marshal(map[string]any{"path": path, "offset": offset, "limit": 100})
		raw, err := e.fileCapability(context.Background(), "files.read", args)
		if err != nil || len(raw) > kernel.MaxHostBytes {
			t.Fatalf("RPC page not bounded: bytes=%d %v", len(raw), err)
		}
		var page hostfiles.ReadResult
		if err = json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.Offset != offset || page.NextOffset <= offset || page.Content != strings.Repeat(line, page.NextOffset-offset) || page.Truncated != (page.NextOffset < 100) {
			t.Fatalf("bad pagination: %#v", page)
		}
		total += page.NextOffset - offset
		offset = page.NextOffset
	}
	if total != 100 {
		t.Fatal("lost or duplicated lines")
	}
}

func TestKernelFileReadLargeEscapedPagesDoNotKillRPC(t *testing.T) {
	line := strings.Repeat("é\t<>&", 1200) + "\n"
	path := filepath.Join(t.TempDir(), "escaped.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat(line, 100)), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	p := reviewProvider(func(_ context.Context, r provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			code := `import stead; page = stead.files.read(path=` + strconvQuote(path) + `,limit=100); print(page["offset"],page["next_offset"],page["truncated"]); print("alive")`
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("read-page", code)}}, nil
		}
		var output kernel.Result
		if err := json.Unmarshal([]byte(r.Messages[len(r.Messages)-1].Text), &output); err != nil || output.Error != "" || !strings.Contains(output.Stdout, "True") || !strings.Contains(output.Stdout, "alive") {
			t.Fatalf("large read broke kernel RPC: %#v %v", output, err)
		}
		return provider.Result{Text: "read safely"}, nil
	})
	e, id := reviewEngine(t, p)
	if _, err := e.Respond(context.Background(), id, "read long lines"); err != nil {
		t.Fatal(err)
	}
}

func TestSingleLineTooLargeReturnsActionableRPCError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "one-line.txt")
	if err := os.WriteFile(path, []byte(strings.Repeat("\t", 200000)), 0600); err != nil {
		t.Fatal(err)
	}
	args, _ := json.Marshal(map[string]any{"path": path})
	_, err := (&Engine{}).fileCapability(context.Background(), "files.read", args)
	if err == nil || !strings.Contains(err.Error(), "read it with Python directly") {
		t.Fatalf("unreadable line error not actionable: %v", err)
	}
}

func TestLocalFileCapabilitiesFollowPythonCWDAndStrictHost(t *testing.T) {
	ctx := context.Background()
	hostDir := t.TempDir()
	workDir := t.TempDir()
	hostNote := filepath.Join(hostDir, "note.txt")
	workNote := filepath.Join(workDir, "note.txt")
	if err := os.WriteFile(hostNote, []byte("host-side\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(workNote, []byte("work-side\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(workDir, "sub", "deep")
	if err := os.MkdirAll(deep, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "sub", "nested.txt"), []byte("nested-target\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "nested.txt"), []byte("wrong-lexical\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(deep, filepath.Join(workDir, "link")); err != nil {
		t.Fatal(err)
	}

	code := `import os, stead
before = stead.files.read("note.txt")["content"].strip()
os.chdir(` + strconvQuote(workDir) + `)
edit("note.txt", "work-side", "edited-helper")
after = (await stead.a.files.read(path="note.txt"))["content"].strip()
stead.files.write(path="created.txt", content="hello\n")
listed = sorted(e["name"] for e in stead.call("files.list", path=".")["entries"])
found = await stead.acall("files.search", path=".", query="edited-helper")
abs_host = stead.files.read(` + strconvQuote(hostNote) + `)["content"].strip()
sym_parent = stead.files.read("link/../nested.txt")["content"].strip()
assert len(stead.files.search(path="link/..", query="nested-target")["matches"]) == 1
errs = []
for fn in [
    lambda: stead.files.read(""),
    lambda: stead.files.read("~/note.txt"),
    lambda: stead.call("files.read", Path="note.txt"),
    lambda: stead.call("images.attach", Paths=["shot.png"]),
]:
    try:
        fn()
    except Exception as exc:
        errs.append(str(exc))
print(before, after, "created.txt" in listed, len(found["matches"]), abs_host, sym_parent, len(errs), "must be absolute" in errs[0], "must be absolute" in errs[2], "must be absolute" in errs[3])`

	calls := 0
	p := reviewProvider(func(_ context.Context, _ provider.Request) (provider.Result, error) {
		calls++
		if calls == 1 {
			return provider.Result{ToolCalls: []provider.ToolCall{reviewCell("files-cwd", code)}}, nil
		}
		return provider.Result{Text: "done"}, nil
	})
	e, id := reviewEngine(t, p)
	e.Config.WorkingDirectory = hostDir
	e.Models = toolImageCatalog()
	if _, err := e.Respond(ctx, id, "relative files"); err != nil {
		t.Fatal(err)
	}
	messages, err := e.Store.Messages(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var cell kernel.Result
	for _, m := range messages {
		if m.Role == "tool" && m.ToolCallID == "files-cwd" {
			if err := json.Unmarshal([]byte(m.Text), &cell); err != nil {
				t.Fatal(err)
			}
		}
	}
	wantOut := "host-side edited-helper True 1 host-side nested-target 4 True True True"
	if cell.Error != "" || strings.TrimSpace(cell.Stdout) != wantOut {
		t.Fatalf("cell = %+v, want stdout %q", cell, wantOut)
	}
	gotHost, err := os.ReadFile(hostNote)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotHost) != "host-side\n" {
		t.Fatalf("host dir file changed: %q", gotHost)
	}
	gotWork, err := os.ReadFile(workNote)
	if err != nil {
		t.Fatal(err)
	}
	if string(gotWork) != "edited-helper\n" {
		t.Fatalf("work dir file = %q", gotWork)
	}
	gotCreated, err := os.ReadFile(filepath.Join(workDir, "created.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(gotCreated) != "hello\n" {
		t.Fatalf("created file = %q", gotCreated)
	}

	// Go boundary rejects unresolved relative, empty, missing and wrong-case paths,
	// including when a namesake exists in the Go process cwd ("files.go").
	for _, tc := range []struct {
		method string
		args   string
	}{
		{"files.read", `{"path":"files.go"}`},
		{"files.read", `{"Path":"files.go"}`},
		{"files.read", `{"path":""}`},
		{"files.read", `{}`},
		{"files.edit", `{"path":"files.go","old_str":"a","new_str":"b"}`},
		{"files.write", `{"path":"rel.txt","content":"x"}`},
		{"files.list", `{"path":"."}`},
		{"files.search", `{"path":".","query":"fileCapability"}`},
	} {
		if _, err := e.fileCapability(ctx, tc.method, json.RawMessage(tc.args)); err == nil || !strings.Contains(err.Error(), "must be absolute") {
			t.Fatalf("%s(%s) err = %v, want absolute error", tc.method, tc.args, err)
		}
	}
	imgPath, _ := toolImageFixture(t, 0)
	imgCtx := toolImageContext(&cellImages{vision: true})
	for _, raw := range []string{
		`{"paths":["shot.png"]}`,
		`{"Paths":["shot.png"]}`,
		`{"paths":[""]}`,
		`{"paths":[` + strconvQuote(imgPath) + `,"shot.png"]}`,
	} {
		if _, err := e.fileCapability(imgCtx, "images.attach", json.RawMessage(raw)); err == nil || !strings.Contains(err.Error(), "must be absolute") {
			t.Fatalf("images.attach(%s) err = %v, want absolute error", raw, err)
		}
	}
}
