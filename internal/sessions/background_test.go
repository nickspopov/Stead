package sessions

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func TestBackgroundSessionPersistenceAndSingleSourceOfTruth(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	svc, err := New(Config{
		Store:   st,
		Cleanup: func(context.Context, string) error { return nil },
		Resolve: func(_ context.Context, s Selection) (Selection, error) {
			return Selection{Provider: "fixture", Model: "m1", Thinking: "medium"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	normal, err := svc.Create(ctx, CreateOptions{Name: "normal", CWD: dir})
	if err != nil {
		t.Fatal(err)
	}
	if normal.Background {
		t.Fatalf("default Background = true, want false")
	}

	bg, err := svc.Create(ctx, CreateOptions{Name: "worker", CWD: dir, Background: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bg.Background {
		t.Fatalf("created Background = false, want true")
	}

	// Catalog JSON must not duplicate Background (conversations.background is the single source of truth).
	raw, err := st.GetState(ctx, CatalogKey)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"background"`) {
		t.Fatalf("catalog JSON duplicated background field: %s", string(raw))
	}

	got, err := svc.Get(ctx, bg.ID)
	if err != nil || !got.Background {
		t.Fatalf("Get(%s).Background = %v, %v; want true, nil", bg.ID, got.Background, err)
	}
	list, err := svc.List(ctx, false)
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v, %v", list, err)
	}
	byID := map[string]Session{}
	for _, item := range list {
		byID[item.ID] = item
	}
	if byID[normal.ID].Background || !byID[bg.ID].Background {
		t.Fatalf("List Background flags wrong: normal=%v bg=%v", byID[normal.ID].Background, byID[bg.ID].Background)
	}

	// Resident rejects Background: true.
	svcRes, err := New(Config{
		Store:   st,
		Cleanup: func(context.Context, string) error { return nil },
		Resolve: func(_ context.Context, s Selection) (Selection, error) {
			return Selection{Provider: "anthropic", Model: "claude-opus-5-5"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svcRes.CreateResident(ctx, CreateOptions{Name: "Resident", CWD: dir, Background: true}, store.ResidentSettings{}); !errors.Is(err, ErrResident) {
		t.Fatalf("CreateResident with Background = %v; want ErrResident", err)
	}
}
