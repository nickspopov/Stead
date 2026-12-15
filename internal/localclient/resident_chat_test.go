package localclient

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

func TestChatReadsTheProfileScopedPage(t *testing.T) {
	socket := filepath.Join(shortDir(t), "d.sock")
	var query []string
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/profiles/p1/conversations/{id}/chat", func(w http.ResponseWriter, r *http.Request) {
		query = append(query, r.PathValue("id")+"?"+r.URL.RawQuery)
		json.NewEncoder(w).Encode(localapi.ChatPage{ConversationID: r.PathValue("id"), HasMore: true, NextBefore: "k2"})
	})
	listen(t, socket, 0600, mux)
	client, err := NewSocket(socket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Chat(context.Background(), "r/1", "", 0); err == nil {
		t.Fatal("unscoped client read a chat")
	}
	scoped := client.Profile("p1")
	page, err := scoped.Chat(context.Background(), "r/1", "", 0)
	if err != nil || page.ConversationID != "r/1" || !page.HasMore || page.NextBefore != "k2" {
		t.Fatalf("Chat = %+v, %v", page, err)
	}
	if _, err := scoped.Chat(context.Background(), "r/1", page.NextBefore, 20); err != nil {
		t.Fatal(err)
	}
	if len(query) != 2 || query[0] != "r/1?" || query[1] != "r/1?before=k2&limit=20" {
		t.Fatalf("requests = %q", query)
	}
}
