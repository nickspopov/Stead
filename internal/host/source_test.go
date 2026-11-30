package host_test

import (
	"context"
	"testing"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/store"
)

// Local text that looks like a host label is still owner input.
func TestLocalSubmitIsOwnerInputWhateverItsText(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, &scripted{}, "")
	conversation := f.create(t, "create", "work")
	requests := []string{"in-1", "in-2"}
	works := []string{}
	for i, text := range []string{"[bash-done]\n{}", `Subagent "x" (id) completed.`} {
		r, err := f.h.SendInput(ctx, host.InputRequest{RequestID: requests[i], ConversationID: conversation, Text: text})
		if err != nil {
			t.Fatal(err)
		}
		works = append(works, r.WorkID)
		waitWork(t, f.h, requests[i], "completed")
	}
	rows, _, err := f.e.Store.MessagesAfter(ctx, conversation, 0, 10, 1024)
	if err != nil || len(rows) != 4 {
		t.Fatalf("rows %+v %v", rows, err)
	}
	for i, row := range rows {
		want := store.Source{Kind: "assistant"}
		if row.Role == "user" {
			want = store.Source{Kind: "owner", Via: "local", WorkID: works[i/2], RequestID: requests[i/2]}
		}
		if row.Source == nil || *row.Source != want || row.RunID == "" || row.CreatedNS == 0 {
			t.Errorf("row %d %s: source %+v run %q", i, row.Role, row.Source, row.RunID)
		}
	}
	if rows[0].RunID != rows[1].RunID || rows[2].RunID != rows[3].RunID || rows[0].RunID == rows[2].RunID {
		t.Fatalf("run ids %q %q %q %q", rows[0].RunID, rows[1].RunID, rows[2].RunID, rows[3].RunID)
	}
}
