package engine

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestFilesSendReportsTheRoute(t *testing.T) {
	e, _, root := roleEngine(t)
	var local *LocalFile
	e.SendFile = func(context.Context, string, string, string) (*LocalFile, error) { return local, nil }
	call := func() string {
		raw, err := e.capability(context.Background(), root, "files.send", json.RawMessage(`{"path":"/staged/report.md"}`))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if got := call(); got != `"queued for delivery"` {
		t.Fatalf("Slack result %s", got)
	}
	local = &LocalFile{Path: "/home/local-artifacts/c/1-report.md", Bytes: 9, SHA256: "abc"}
	var receipt LocalFile
	if err := json.Unmarshal([]byte(call()), &receipt); err != nil {
		t.Fatal(err)
	}
	if receipt.Route != "local" || receipt.Status != "stored" || receipt.Path != local.Path || receipt.Bytes != 9 || !strings.Contains(receipt.Note, "artifacts.publish") {
		t.Fatalf("local receipt %+v", receipt)
	}
}
