package store

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestSniffArtifactMIME(t *testing.T) {
	ftyp := func(major, compat string) []byte {
		return []byte("\x00\x00\x00\x18ftyp" + major + "\x00\x00\x02\x00" + compat + "xxxx")
	}
	for _, c := range []struct {
		head []byte
		want string
	}{
		{ftyp("isom", "iso2avc1"), "video/mp4"},
		{ftyp("mp42", "mp41isom"), "video/mp4"},
		{ftyp("qt  ", "qt  "), "video/quicktime"},
		{[]byte("\x1a\x45\xdf\xa3\x01\x00\x00\x00"), "video/webm"},
		{[]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR"), "image/png"},
		{[]byte("\xff\xd8\xff\xe0"), "image/jpeg"},
		{ftyp("heic", "mif1heic"), ""},
		{[]byte("plain text"), ""},
	} {
		got, err := sniffArtifactMIME(c.head)
		if got != c.want || (err == nil) != (c.want != "") {
			t.Errorf("%q: %q %v, want %q", c.head[:8], got, err, c.want)
		}
	}
}

func artifactStore(t *testing.T) (*Store, string) {
	t.Helper()
	home := t.TempDir()
	s, err := Open(filepath.Join(home, "state.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, filepath.Join(home, "artifacts", "default")
}

func mp4(size int, fill byte) []byte {
	data := []byte("\x00\x00\x00\x18ftypisom\x00\x00\x02\x00isomiso2")
	return append(data, bytes.Repeat([]byte{fill}, size-len(data))...)
}

func TestPublishArtifactEvictsOldestBeyondCap(t *testing.T) {
	ctx := context.Background()
	s, dir := artifactStore(t)
	old := ArtifactRetentionBytes
	ArtifactRetentionBytes = 1000
	t.Cleanup(func() { ArtifactRetentionBytes = old })
	conv, err := s.CreateConversation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(call string, data []byte) Artifact {
		a, err := s.PublishArtifact(ctx, Artifact{ConversationID: conv, ToolCallID: call, RunID: "r", Name: call + ".mp4"}, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	first := publish("a", mp4(400, 'a'))
	same := publish("b", mp4(400, 'a')) // same content: stored once, counted once
	second := publish("c", mp4(400, 'c'))
	if first.SHA256 != same.SHA256 || first.Bytes != 400 || first.MIME != "video/mp4" {
		t.Fatalf("first = %+v same = %+v", first, same)
	}
	for _, a := range []Artifact{first, same, second} {
		if _, f, err := s.OpenArtifact(ctx, a.ID); err != nil {
			t.Fatalf("open %d before cap: %v", a.ID, err)
		} else {
			f.Close()
		}
	}
	third := publish("d", mp4(400, 'd')) // 1200 live bytes: rows a and b (one file) go
	for _, a := range []Artifact{first, same} {
		if _, _, err := s.OpenArtifact(ctx, a.ID); !errors.Is(err, ErrArtifactGone) {
			t.Fatalf("evicted %d: %v", a.ID, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, first.SHA256)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evicted file kept: %v", err)
	}
	_, f, err := s.OpenArtifact(ctx, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(f)
	f.Close()
	if !bytes.Equal(got, mp4(400, 'd')) {
		t.Fatal("stored bytes differ")
	}
	found, err := s.ArtifactsForCalls(ctx, conv, []string{"a", "c", "d"})
	if err != nil || len(found) != 3 || !found["a"][0].Evicted || found["c"][0].Evicted {
		t.Fatalf("found = %+v %v", found, err)
	}
	if _, _, err := s.OpenArtifact(ctx, 99); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
	if messages, err := s.Messages(ctx, conv); err != nil || len(messages) != 0 {
		t.Fatalf("artifacts became messages: %v %v", messages, err)
	}
	// A huge new artifact is kept even if it alone exceeds the cap.
	big := publish("e", mp4(1500, 'e'))
	if _, f, err := s.OpenArtifact(ctx, big.ID); err != nil {
		t.Fatalf("newest evicted: %v", err)
	} else {
		f.Close()
	}
}

func TestPublishArtifactRejectsUnsupportedContent(t *testing.T) {
	s, dir := artifactStore(t)
	if _, err := s.PublishArtifact(context.Background(), Artifact{ConversationID: "c"}, bytes.NewReader([]byte("#!/bin/sh\necho hi\n"))); err == nil {
		t.Fatal("script accepted")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("temporary files left: %v", entries)
	}
	memory, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer memory.Close()
	if _, err = memory.PublishArtifact(context.Background(), Artifact{}, bytes.NewReader(mp4(100, 'x'))); err == nil {
		t.Fatal("memory store published")
	}
}
