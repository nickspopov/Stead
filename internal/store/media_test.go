package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

func TestImageDescriptorsAndBytes(t *testing.T) {
	ctx := context.Background()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	conv, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Decoded sizes 3, 2 and 1 bytes: no, one and two padding characters.
	images := `[{"mimeType":"image/png","data":"AAAA"},{"mimeType":"image/gif","data":"AAA="},{"mimeType":"image/jpeg","data":"AA=="}]`
	ids, err := s.AppendBatch(ctx, conv, []Message{{Role: "user", Images: json.RawMessage(images)}, {Role: "user", Text: "plain"}})
	if err != nil {
		t.Fatal(err)
	}
	page, _, err := s.MessagesAfter(ctx, conv, 0, 10, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []ImageInfo{{"image/png", 3}, {"image/gif", 2}, {"image/jpeg", 1}}
	if len(page) != 2 || page[0].Images != 3 || len(page[0].Attachments) != 3 || page[1].Images != 0 || page[1].Attachments != nil {
		t.Fatalf("views = %+v", page)
	}
	for i, info := range want {
		if page[0].Attachments[i] != info {
			t.Fatalf("attachment %d = %+v, want %+v", i, page[0].Attachments[i], info)
		}
	}
	mime, data, err := s.MessageImage(ctx, conv, ids[0], 1)
	if err != nil || mime != "image/gif" || data != "AAA=" {
		t.Fatalf("image = %q %q %v", mime, data, err)
	}
	for _, c := range []struct {
		conv  string
		id    int64
		index int
	}{{conv, ids[0], 3}, {conv, ids[1], 0}, {other, ids[0], 0}} {
		if _, _, err := s.MessageImage(ctx, c.conv, c.id, c.index); !errors.Is(err, ErrNotFound) {
			t.Fatalf("image %+v err = %v", c, err)
		}
	}
}
