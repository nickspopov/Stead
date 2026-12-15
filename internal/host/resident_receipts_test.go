package host

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestChatReceipts(t *testing.T) {
	h := &Host{Home: t.TempDir()}
	page := localapi.ChatPage{Items: []localapi.ChatItem{
		{Kind: "input", Audience: "slack"}, {Kind: "final", Audience: "local"},
		{Kind: "final", Audience: "slack", InputKey: "slack:old:1"},
		{Kind: "final", Audience: "slack", InputKey: "slack:current:1"},
		{Kind: "message", Audience: "slack", InputKey: "slack:current:1", ActionID: "a"},
		{Kind: "reaction", Audience: "slack", InputKey: "slack:current:1", ActionID: "b"},
		{Kind: "final", Audience: "slack", InputKey: "slack:current:2"},
	}}
	check := func(want ...string) {
		t.Helper()
		if err := h.ChatReceipts(t.Context(), &page); err != nil {
			t.Fatal(err)
		}
		for i, s := range want {
			if got := page.Items[i].Delivery; got != s {
				t.Fatalf("item %d: got %q want %q", i, got, s)
			}
		}
	}
	check("", "", "unknown", "unknown", "unknown", "unknown", "unknown")
	db, err := sql.Open("sqlite", filepath.Join(h.Home, "slack.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	defer func() {
		if h.slackDB != nil {
			h.slackDB.Close()
		}
	}()
	if _, err = db.Exec(`CREATE TABLE transport_metadata(key,value); INSERT INTO transport_metadata VALUES ('ledger_id','current');
 CREATE TABLE outbox(inbox_seq,operation,dedup_key,state); INSERT INTO outbox VALUES
 (1,'post',NULL,'accepted'),(1,'post',NULL,'pending'),(1,'other',NULL,'unknown'),
 (NULL,'post','resident/a/0','accepted'),(NULL,'post','resident/aa/0','rejected'),
 (NULL,'post','resident/b/0','sending')`); err != nil {
		t.Fatal(err)
	}
	check("", "", "unknown", "queued", "delivered", "sending", "not_queued")
	if _, err = db.Exec(`UPDATE outbox SET state='rejected' WHERE state IN ('sending','pending')`); err != nil {
		t.Fatal(err)
	}
	check("", "", "unknown", "unknown", "delivered", "rejected", "not_queued")
	b, err := json.Marshal(page)
	if err != nil || strings.Contains(string(b), "slack:") {
		t.Fatalf("wire page: %s %v", b, err)
	}
}
