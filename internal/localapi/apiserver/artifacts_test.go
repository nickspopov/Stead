package apiserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

func getWithHeaders(t *testing.T, d *daemon, path string, headers ...string) (*http.Response, []byte) {
	t.Helper()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", d.socket)
	}}
	defer transport.CloseIdleConnections()
	request, _ := http.NewRequest(http.MethodGet, "http://stead"+path, nil)
	for i := 0; i+1 < len(headers); i += 2 {
		request.Header.Set(headers[i], headers[i+1])
	}
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, _ := io.ReadAll(response.Body)
	return response, data
}

func TestArtifactsOnStepsServedWithRangeAndEvicted(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	conv := createLocal(t, d, "artifacts-1", "")
	if _, err := d.host.Store.AppendBatch(ctx, conv, []store.Message{
		{Role: "assistant", ToolCallID: "c1", ToolName: "python_repl", Arguments: `{"code":"publish"}`},
		{Role: "tool", ToolCallID: "c1", ToolName: "python_repl", Text: `{"stdout":""}`},
	}); err != nil {
		t.Fatal(err)
	}
	old := store.ArtifactRetentionBytes
	store.ArtifactRetentionBytes = 1000
	t.Cleanup(func() { store.ArtifactRetentionBytes = old })
	video := append([]byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2"), bytes.Repeat([]byte("v0123456789"), 60)...)
	first, err := d.host.Store.PublishArtifact(ctx, store.Artifact{ConversationID: conv, ToolCallID: "c1", RunID: "r", Name: "screen.mp4", Caption: "demo"}, bytes.NewReader(video))
	if err != nil {
		t.Fatal(err)
	}
	page, err := d.client.HistoryAfter(ctx, conv, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Rows) != 1 || page.Rows[0].Step == nil || len(page.Rows[0].Step.Artifacts) != 1 {
		t.Fatalf("rows = %+v", page.Rows)
	}
	if a := page.Rows[0].Step.Artifacts[0]; a.ID != first.ID || a.Name != "screen.mp4" || a.MIME != "video/mp4" || a.Bytes != int64(len(video)) || a.Caption != "demo" || a.Evicted || a.CreatedAt.IsZero() {
		t.Fatalf("artifact = %+v", a)
	}

	path := func(id int64) string { return fmt.Sprintf("/v1/profiles/default/artifacts/%d", id) }
	response, body := getWithHeaders(t, d, path(first.ID), "Range", "bytes=0-99")
	if response.StatusCode != http.StatusPartialContent || response.Header.Get("Content-Range") != fmt.Sprintf("bytes 0-99/%d", len(video)) ||
		response.Header.Get("Content-Type") != "video/mp4" || !bytes.Equal(body, video[:100]) {
		t.Fatalf("range: %d %v %d bytes", response.StatusCode, response.Header, len(body))
	}
	response, body = getWithHeaders(t, d, path(first.ID))
	if response.StatusCode != http.StatusOK || response.Header.Get("Accept-Ranges") != "bytes" || !bytes.Equal(body, video) {
		t.Fatalf("full: %d %v %d bytes", response.StatusCode, response.Header, len(body))
	}

	// A second 684-byte artifact exceeds the 1000-byte test cap: the oldest goes.
	second, err := d.host.Store.PublishArtifact(ctx, store.Artifact{ConversationID: conv, ToolCallID: "c1", RunID: "r", Name: "b.mp4"}, bytes.NewReader(append(video[:len(video)-1], 'x')))
	if err != nil {
		t.Fatal(err)
	}
	response, body = getWithHeaders(t, d, path(first.ID), "Range", "bytes=0-99")
	var apiErr localapi.Error
	json.Unmarshal(body, &apiErr)
	if response.StatusCode != http.StatusGone || apiErr.Code != localapi.CodeGone {
		t.Fatalf("evicted: %d %s", response.StatusCode, body)
	}
	if response, _ = getWithHeaders(t, d, path(second.ID)); response.StatusCode != http.StatusOK {
		t.Fatalf("newest: %d", response.StatusCode)
	}
	page, err = d.client.HistoryAfter(ctx, conv, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if got := page.Rows[0].Step.Artifacts; len(got) != 2 || !got[0].Evicted || got[1].Evicted {
		t.Fatalf("after eviction = %+v", got)
	}
	if response, _ = getWithHeaders(t, d, path(second.ID+1)); response.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown: %d", response.StatusCode)
	}
	if response, _ = getWithHeaders(t, d, "/v1/profiles/default/artifacts/x"); response.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad id: %d", response.StatusCode)
	}
	if response, _ = getWithHeaders(t, d, "/v1/profiles/other/artifacts/1"); response.StatusCode != http.StatusNotFound {
		t.Fatalf("other profile: %d", response.StatusCode)
	}
}
