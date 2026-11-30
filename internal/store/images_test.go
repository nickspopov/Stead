package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

func TestImagesPersistSearchAndLegacyReopen(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	if err := s.Append(ctx, id, Message{Role: "user", Text: "before image support"}); err != nil {
		t.Fatal(err)
	}
	// Recreate the immediately preceding development schema using real SQLite.
	execTestSQL(t, s, "ALTER TABLE messages DROP COLUMN images")
	before := int64(0)
	if err := s.db.QueryRow("SELECT id FROM messages WHERE conversation_id = ?", id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	old := history(t, reopened, id)
	if len(old) != 1 || old[0].ID != before || old[0].Images != nil {
		t.Fatalf("legacy history changed: %#v", old)
	}
	images := json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`)
	if err := reopened.Append(ctx, id, Message{Role: "user", Text: "image request", Images: images}); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Append(ctx, id, Message{Role: "user", Images: json.RawMessage(`[{`)}); err == nil {
		t.Fatal("invalid JSON images accepted")
	}
	want := history(t, reopened, id)
	if len(want) != 2 || string(want[1].Images) != string(images) {
		t.Fatalf("images = %#v", want)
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
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("image reopen = %#v, want %#v", got, want)
	}
	hits, err := again.Search(ctx, "image request", 10)
	if err != nil || len(hits) != 1 || !reflect.DeepEqual(hits[0].Message, want[1]) {
		t.Fatalf("image search = %#v, %v", hits, err)
	}
}

func TestStartRunWithImagesAtomic(t *testing.T) {
	ctx := context.Background()
	s, path := openTestStore(t)
	id := conversation(t, s)
	image := json.RawMessage(`[{"mimeType":"image/png","data":"aW1hZ2U="}]`)
	execTestSQL(t, s, `CREATE TRIGGER reject_image_run BEFORE INSERT ON runs BEGIN SELECT RAISE(ABORT, 'injected run failure'); END`)
	if _, err := s.StartRunWithImages(ctx, id, "must rollback", image); err == nil {
		t.Fatal("injected start succeeded")
	}
	if got := history(t, s, id); len(got) != 0 {
		t.Fatalf("partial image input = %#v", got)
	}
	execTestSQL(t, s, `DROP TRIGGER reject_image_run`)
	if _, err := s.StartRunWithImages(ctx, id, "invalid", json.RawMessage(`[{`)); err == nil {
		t.Fatal("invalid image accepted")
	}
	run, err := s.StartRunWithImages(ctx, id, "image input", image)
	if err != nil {
		t.Fatal(err)
	}
	if got := runStatus(t, s, run); got != "running" {
		t.Fatalf("status = %s", got)
	}
	want := history(t, s, id)
	if len(want) != 1 || want[0].Text != "image input" || string(want[0].Images) != string(image) {
		t.Fatalf("image input = %#v", want)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if got := history(t, reopened, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("reopen image input = %#v", got)
	}
	if got := runStatus(t, reopened, run); got != "running" {
		t.Fatalf("reopened status = %s", got)
	}
}
