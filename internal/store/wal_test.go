package store

import "testing"

func TestFileStoreWritesWithOpenReader(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "fresh"
		if legacy {
			name = "upgrade"
		}
		t.Run(name, func(t *testing.T) {
			s, path := openTestStore(t)
			id := conversation(t, s)
			if legacy {
				var mode string
				if err := s.db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
					t.Fatalf("seed mode %q: %v", mode, err)
				}
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				var err error
				s, err = Open(path)
				if err != nil {
					t.Fatal(err)
				}
				defer s.Close()
			}
			reader, err := OpenReadOnly(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reader.Close()
			tx, err := reader.db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			checkSnapshot := func() {
				t.Helper()
				var n int
				if err := tx.QueryRow("SELECT count(*) FROM messages").Scan(&n); err != nil || n != 0 {
					t.Fatalf("reader sees %d messages: %v", n, err)
				}
			}
			checkSnapshot()
			if err := s.Append(t.Context(), id, Message{Role: "user", Text: "during read"}); err != nil {
				t.Fatal(err)
			}
			checkSnapshot()
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if got := history(t, reader, id); len(got) != 1 || got[0].Text != "during read" {
				t.Fatalf("after read: %#v", got)
			}
			s.db.SetMaxIdleConns(0)
			for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2"} {
				var got string
				if err := s.db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
					t.Fatalf("%s on a new connection: %q, want %q: %v", pragma, got, want, err)
				}
			}
		})
	}
}
