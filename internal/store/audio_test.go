package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestAudioMigratesPopulatedStoreAndStaysOutOfReadViews(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	images := json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`)
	if err := s.Append(ctx, id, Message{Role: "user", Text: "before audio support", Images: images}); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, "ALTER TABLE messages DROP COLUMN audio")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	old := history(t, reopened, id)
	if len(old) != 1 || old[0].Audio != nil || string(old[0].Images) != string(images) {
		t.Fatalf("legacy history changed: %#v", old)
	}
	audio := json.RawMessage(`{"mimeType":"audio/wav","data":"UklGRgAAAABXQVZFAA=="}`)
	if err := reopened.Append(ctx, id, Message{Role: "tool", ToolCallID: "c", Text: "listened", Images: images, Audio: audio}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Append(ctx, id, Message{Role: "tool", Audio: json.RawMessage(`{`)}); err == nil {
		t.Fatal("invalid JSON audio accepted")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	got := history(t, again, id)
	if len(got) != 2 || got[0].Audio != nil || string(got[1].Audio) != string(audio) || string(got[1].Images) != string(images) {
		t.Fatalf("audio reopen = %#v", got)
	}
	page, err := again.RecallRead(ctx, "", got[1].ID, 0, 1, 0, 0, MaxRecallBytes)
	if err != nil || len(page.Messages) != 2 || page.Messages[0].Audio != nil || page.Messages[1].Audio == nil || *page.Messages[1].Audio != (ImageInfo{"audio/wav", 13}) {
		t.Fatalf("recall = %+v, %v", page, err)
	}
	hits, err := again.Search(ctx, "listened", 10)
	if err != nil || len(hits) != 1 || hits[0].Message.Audio != nil {
		t.Fatalf("search = %#v, %v", hits, err)
	}
	recent, err := again.RecentMessages(ctx, id, 2)
	if err != nil || len(recent) != 2 || recent[1].Audio != nil {
		t.Fatalf("recent = %#v, %v", recent, err)
	}
	views, _, err := again.MessagesAfter(ctx, id, 0, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := json.Marshal(views); strings.Contains(string(data), "UklGR") {
		t.Fatalf("message views carry audio bytes: %s", data)
	}
	if data, _ := json.Marshal(page); strings.Contains(string(data), "UklGR") {
		t.Fatalf("recall carries audio bytes: %s", data)
	}
}
