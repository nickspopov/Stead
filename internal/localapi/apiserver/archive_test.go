package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/store"
)

// Imported history is listed only with origin=archive, reads without the
// provenance line in rows, content pages and search, and admits no mutation.
func TestArchivesListReadSearchAndRefuseMutations(t *testing.T) {
	d := startDaemon(t)
	ctx := context.Background()
	at := func(minute int) int64 {
		return time.Date(2025, 3, 1, 9, 0, 0, 0, time.UTC).Add(time.Duration(minute) * time.Minute).UnixNano()
	}
	long := strings.Repeat("界", 100<<10) + " tail"
	deep := []store.Message{}
	for i := range 150 {
		deep = append(deep, store.Message{Role: []string{"user", "assistant"}[i%2], Text: fmt.Sprintf("step %d", i), CreatedNS: at(i)})
	}
	deep[3].Text = "needle in the deep past"
	if err := d.host.Store.ImportArchive(ctx, []store.ArchiveConversation{
		{ID: "titled", Title: "Database choice\nextra", Messages: []store.Message{{Role: "user", Text: "Which database?", CreatedNS: at(0)}, {Role: "assistant", Text: long, CreatedNS: at(200)}}},
		{ID: "deep", Messages: deep},
	}); err != nil {
		t.Fatal(err)
	}
	titled, untitled := store.ArchiveConversationID("titled"), store.ArchiveConversationID("deep")
	local := createLocal(t, d, "archive-local", "")

	if list, err := d.client.Conversations(ctx, "", 50, ""); err != nil || len(list.Conversations) != 1 || list.Conversations[0].ID != local {
		t.Fatalf("default list = %+v, %v", list, err)
	}
	first, err := d.client.Conversations(ctx, localapi.OriginArchive, 1, "")
	if err != nil || len(first.Conversations) != 1 || first.NextCursor == "" {
		t.Fatalf("first archive page = %+v, %v", first, err)
	}
	second, err := d.client.Conversations(ctx, localapi.OriginArchive, 1, first.NextCursor)
	if err != nil || len(second.Conversations) != 1 || second.NextCursor != "" {
		t.Fatalf("second archive page = %+v, %v", second, err)
	}
	a, b := first.Conversations[0], second.Conversations[0]
	if a.ID != titled || a.Title != "Database choice" || a.Origin != localapi.OriginArchive || a.Writable || a.LastActivityAt == nil || !a.LastActivityAt.Equal(time.Unix(0, at(200))) ||
		b.ID != untitled || b.Title != "step 0" || b.Writable || !b.LastActivityAt.Equal(time.Unix(0, at(149))) {
		t.Fatalf("archives = %+v %+v", a, b)
	}

	snapshot, err := d.client.Snapshot(ctx, titled, 50)
	if err != nil || snapshot.Conversation.Origin != localapi.OriginArchive || snapshot.Conversation.Writable || len(snapshot.Rows) != 2 ||
		snapshot.Rows[0].Text.Text != "Which database?" || snapshot.Rows[0].Text.Bytes != len("Which database?") ||
		snapshot.Rows[1].Text.Bytes != len(long) || !strings.HasPrefix(long, snapshot.Rows[1].Text.Text) || !snapshot.Rows[1].Text.Truncated {
		t.Fatalf("snapshot = %+v, %v", snapshot.Conversation, err)
	}
	var text string
	for offset := 0; ; {
		page, err := d.client.Content(ctx, titled, snapshot.Rows[1].ID, localapi.ContentText, offset, 0)
		if err != nil || page.Bytes != len(long) || page.Offset != offset {
			t.Fatalf("content at %d = %+v, %v", offset, page.Bytes, err)
		}
		text += page.Text
		if page.NextOffset == nil {
			break
		}
		offset = *page.NextOffset
	}
	if text != long {
		t.Fatalf("content pages: %d bytes, want %d", len(text), len(long))
	}

	results, err := d.client.Search(ctx, "needle", 10)
	if err != nil || len(results.Hits) != 1 || results.Hits[0].ConversationID != untitled || results.Hits[0].Snippet.Text != "needle in the deep past" {
		t.Fatalf("search = %+v, %v", results, err)
	}
	target := results.Hits[0].MessageID
	if results, err = d.client.Search(ctx, "imported history", 10); err != nil || len(results.Hits) != 0 {
		t.Fatalf("provenance searched: %+v, %v", results, err)
	}
	page, err := d.client.History(ctx, untitled, target+1, 5)
	if err != nil || len(page.Rows) == 0 || page.Rows[len(page.Rows)-1].ID != target || page.Rows[len(page.Rows)-1].Text.Text != "needle in the deep past" {
		t.Fatalf("history around the hit = %+v, %v", page, err)
	}

	for _, typ := range []string{localapi.CommandInputSubmit, localapi.CommandConversationStop, localapi.CommandModelSet, localapi.CommandConversationRename,
		localapi.CommandContextCompact, localapi.CommandChannelDeliver, localapi.CommandQueueCancel, localapi.CommandAgentCancel} {
		status, apiErr := post(t, d, `{"request_id":"archive-`+typ+`","type":"`+typ+`","conversation_id":"`+titled+`","payload":{"text":"hi","mode":"follow_up"}}`)
		if status != http.StatusForbidden || apiErr.Code != localapi.CodeReadOnly {
			t.Fatalf("%s on an archive: %d %+v", typ, status, apiErr)
		}
	}
	if _, err = d.client.StageAttachment(ctx, titled, "a.txt", "text/plain", []byte("x")); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("stage attachment: %v", err)
	}
	if _, err = d.client.StageAttachmentPath(ctx, titled, d.home); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("stage attachment path: %v", err)
	}
	if err = d.client.DeleteStaged(ctx, titled, "missing"); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("delete staged attachment: %v", err)
	}
	if _, err = d.client.AppendVoice(ctx, titled, "call", 0, nil, 0); apiCode(err) != localapi.CodeReadOnly {
		t.Fatalf("voice: %v", err)
	}
	if snapshot, err = d.client.Snapshot(ctx, titled, 1); err != nil || snapshot.Conversation.LastRun != nil || snapshot.Queue.Pending != 0 || len(snapshot.Queue.Items) != 0 {
		t.Fatalf("archive after refused commands = %+v %+v, %v", snapshot.Conversation, snapshot.Queue, err)
	}

	gateway, err := NewGatewayHandler(Config{Host: d.host, Hub: d.hub, Instance: "test1", State: func() string { return "running" }})
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	gateway.ServeHTTP(w, httptest.NewRequest("GET", "/v1/profiles/default/conversations?origin=archive", nil))
	var list localapi.ConversationList
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Conversations) != 2 || list.Conversations[0].ID != titled {
		t.Fatalf("gateway archives: %d %s", w.Code, w.Body)
	}
}
