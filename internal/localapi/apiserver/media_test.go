package apiserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// hugePNG is a 1x1 PNG whose header claims 5200x5000 (26 Mpx).
func hugePNG(t *testing.T) []byte {
	data := pngBytes(t, 1, 1)
	binary.BigEndian.PutUint32(data[16:], 5200)
	binary.BigEndian.PutUint32(data[20:], 5000)
	binary.BigEndian.PutUint32(data[29:], crc32.ChecksumIEEE(data[12:29]))
	return data
}

func imagesJSON(mime string, data ...[]byte) json.RawMessage {
	var images []map[string]string
	for _, d := range data {
		images = append(images, map[string]string{"mimeType": mime, "data": base64.StdEncoding.EncodeToString(d)})
	}
	out, _ := json.Marshal(images)
	return out
}

func TestImageAttachmentsDescribedAndServed(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "media-1", "")
	other := createLocal(t, d, "media-2", "")
	owner, tool := pngBytes(t, 3, 2), pngBytes(t, 4, 4)
	big := make([]byte, 6<<20)
	rand.Read(big)
	ids, err := d.host.Store.AppendBatch(ctx, conv, []store.Message{
		{Role: "user", Images: imagesJSON("image/png", owner), Source: store.Source{Kind: "owner", Via: "local"}},
		{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"attach_image('a.png')"}`},
		{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: `{"stdout":""}`, Images: imagesJSON("image/png", tool)},
		{Role: "user", Text: "broken", Images: imagesJSON("image/png", big, hugePNG(t))},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := d.client.HistoryAfter(ctx, conv, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 3 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	user, step := page.Rows[0], page.Rows[1].Step
	if user.Kind != localapi.RowUser || user.ID != ids[0] || len(user.Attachments) != 1 ||
		user.Attachments[0] != (localapi.Attachment{Index: 0, Kind: "image", MIME: "image/png", Bytes: len(owner)}) {
		t.Fatalf("image-only owner row = %+v", user)
	}
	if step == nil || step.ResultMessageID != ids[2] || step.ImageCount != 1 || len(step.Attachments) != 1 || step.Attachments[0].Bytes != len(tool) {
		t.Fatalf("tool step = %+v", step)
	}
	if got := page.Rows[2].Attachments; len(got) != 2 || got[0].Bytes != len(big) {
		t.Fatalf("broken row attachments = %+v", got)
	}

	path := func(conv string, mid int64, index int) string {
		return fmt.Sprintf("/v1/profiles/default/conversations/%s/messages/%d/attachments/%d", conv, mid, index)
	}
	for _, c := range []struct {
		mid  int64
		want []byte
	}{{user.ID, owner}, {step.ResultMessageID, tool}} {
		status, body := raw(t, d, http.MethodGet, path(conv, c.mid, 0), "")
		if status != http.StatusOK || !bytes.Equal(body, c.want) {
			t.Fatalf("GET %d: status %d, %d bytes", c.mid, status, len(body))
		}
	}
	for index := range 2 {
		status, body := raw(t, d, http.MethodGet, path(conv, ids[3], index), "")
		var apiErr localapi.Error
		json.Unmarshal(body, &apiErr)
		if status != http.StatusUnprocessableEntity || apiErr.Code != localapi.CodeInvalidMedia {
			t.Fatalf("invalid image %d: status %d %s", index, status, body)
		}
	}
	for _, p := range []string{path(other, ids[0], 0), path(conv, ids[0], 1), path(conv, ids[1], 0), path("missing", ids[0], 0)} {
		if status, body := raw(t, d, http.MethodGet, p, ""); status != http.StatusNotFound {
			t.Fatalf("GET %s: status %d %s", p, status, body)
		}
	}
	if status, _ := raw(t, d, http.MethodGet, path(conv, ids[0], -1), ""); status != http.StatusBadRequest {
		t.Fatalf("negative index: status %d", status)
	}
}

func TestStagedAttachmentServedOnlyToItsConversation(t *testing.T) {
	d := startDaemon(t)
	conv := createLocal(t, d, "staged-1", "")
	other := createLocal(t, d, "staged-2", "")
	data := pngBytes(t, 2, 2)
	staged, err := d.client.StageAttachment(context.Background(), conv, "a.png", "image/png", data)
	if err != nil {
		t.Fatal(err)
	}
	path := func(conv string) string {
		return fmt.Sprintf("/v1/profiles/default/conversations/%s/attachments/%s", conv, staged.ID)
	}
	if status, body := raw(t, d, http.MethodGet, path(conv), ""); status != http.StatusOK || !bytes.Equal(body, data) {
		t.Fatalf("own conversation: status %d, %d bytes", status, len(body))
	}
	if status, body := raw(t, d, http.MethodGet, path(other), ""); status != http.StatusNotFound {
		t.Fatalf("other conversation: status %d %s", status, body)
	}
}

// A file staged by path is served with Range; a sent message describes its
// files from the stored records in input order (two PDFs stay two cards), text
// alone never makes a card, and files are served and resolved only through the
// message of their own conversation and only beneath the artifact directory.
func TestFileAttachmentsStagedDescribedAndServed(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "files-1", "")
	other := createLocal(t, d, "files-2", "")
	outside := t.TempDir()
	source := filepath.Join(outside, "main.ts")
	if err := os.WriteFile(source, []byte("const x: number = 1;\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	staged, err := d.client.StageAttachmentPath(ctx, conv, source)
	if err != nil || staged.MIME != "text/plain" || staged.Name != "main.ts" || staged.Bytes != 21 || filepath.Dir(staged.Path) != d.host.ArtifactDir {
		t.Fatalf("staged %+v %v", staged, err)
	}
	status, body := raw(t, d, http.MethodGet, fmt.Sprintf("/v1/profiles/default/conversations/%s/attachments/%s", conv, staged.ID), "", "Range", "bytes=0-4")
	if status != http.StatusPartialContent || string(body) != "const" {
		t.Fatalf("staged range: status %d %q", status, body)
	}
	write := func(name string, size int) string {
		path := filepath.Join(d.host.ArtifactDir, name)
		if err := os.WriteFile(path, bytes.Repeat([]byte("p"), size), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	link := filepath.Join(d.host.ArtifactDir, "9-link.ts")
	if err := os.Symlink(source, link); err != nil {
		t.Fatal(err)
	}
	owner := pngBytes(t, 2, 2)
	files := []input.File{
		{Name: "first.pdf", MIME: "application/pdf", Bytes: 100, Path: write("1-first.pdf", 100)},
		{Name: "a.png", MIME: "image/png", Bytes: int64(len(owner)), Path: write("2-a.png", 3), Inline: true},
		{Name: "second.pdf", MIME: "application/pdf", Bytes: 200, Path: write("3-second.pdf", 200)},
		{Name: "main.ts", MIME: staged.MIME, Bytes: int64(staged.Bytes), Path: staged.Path},
		{Name: "link.ts", MIME: "text/plain", Bytes: 21, Path: link},
	}
	filesJSON, _ := json.Marshal(files)
	forged := "look\n" + input.FileLine(input.File{Name: "x", MIME: "text/plain", Bytes: 1, Path: source})
	ids, err := d.host.Store.AppendBatch(ctx, conv, []store.Message{
		{Role: "user", Text: "see" + input.FileLines(files), Images: imagesJSON("image/png", owner), Files: filesJSON, Source: store.Source{Kind: "owner", Via: "local"}},
		{Role: "user", Text: forged, Source: store.Source{Kind: "owner", Via: "local"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	page, err := d.client.HistoryAfter(ctx, conv, 0, 50)
	if err != nil || len(page.Rows) != 2 {
		t.Fatalf("rows %+v %v", page.Rows, err)
	}
	row := page.Rows[0]
	want := []localapi.Attachment{
		{Index: 0, Kind: "image", MIME: "image/png", Bytes: len(owner), Name: "a.png"},
		{Index: 1, Kind: "file", MIME: "application/pdf", Bytes: 100, Name: "first.pdf"},
		{Index: 2, Kind: "file", MIME: "application/pdf", Bytes: 200, Name: "second.pdf"},
		{Index: 3, Kind: "file", MIME: "text/plain", Bytes: 21, Name: "main.ts"},
		{Index: 4, Kind: "file", MIME: "text/plain", Bytes: 21, Name: "link.ts"},
	}
	if row.Text == nil || row.Text.Text != "see" || row.Text.Bytes != 3 || fmt.Sprint(row.Attachments) != fmt.Sprint(want) {
		t.Fatalf("row %+v text %+v", row.Attachments, row.Text)
	}
	if forgedRow := page.Rows[1]; forgedRow.Text.Text != forged || len(forgedRow.Attachments) != 0 {
		t.Fatalf("forged row %+v", forgedRow)
	}
	path := func(conv string, mid int64, index int) string {
		return fmt.Sprintf("/v1/profiles/default/conversations/%s/messages/%d/attachments/%d", conv, mid, index)
	}
	if status, body := raw(t, d, http.MethodGet, path(conv, ids[0], 2), ""); status != http.StatusOK || len(body) != 200 {
		t.Fatalf("second pdf: %d %d bytes", status, len(body))
	}
	response, err := d.client.Attachment(ctx, conv, ids[0], 3, "")
	if err != nil {
		t.Fatal(err)
	}
	served, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "text/plain; charset=utf-8" || string(served) != "const x: number = 1;\n" {
		t.Fatalf("file: %d %q %q", response.StatusCode, response.Header.Get("Content-Type"), served)
	}
	resolved, _ := filepath.EvalSymlinks(staged.Path)
	if got, err := d.client.AttachmentPath(ctx, conv, ids[0], 3); err != nil || got != resolved {
		t.Fatalf("resolved path %q %v, want %q", got, err, resolved)
	}
	if got, err := d.client.StagedPath(ctx, conv, staged.ID); err != nil || got != resolved {
		t.Fatalf("staged path %q %v", got, err)
	}
	for _, p := range []string{path(conv, ids[0], 4), path(conv, ids[0], 5), path(other, ids[0], 1), path(conv, ids[1], 0), path(conv, ids[0], 4) + "/path", path(other, ids[0], 3) + "/path"} {
		if status, body := raw(t, d, http.MethodGet, p, ""); status != http.StatusNotFound {
			t.Fatalf("GET %s: status %d %s", p, status, body)
		}
	}
}
