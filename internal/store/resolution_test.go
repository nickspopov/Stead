package store

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestResidentFoldsOrderByStartThenLevel(t *testing.T) {
	s, resident, _, folds := periodStore(t)
	got, err := s.ResidentFolds(context.Background(), resident)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if want := []int64{folds["D"], folds["A"], folds["B"], folds["C"], folds["E"]}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("folds %v, want %v", ids, want)
	}
	after, err := s.ResidentFoldsAfter(context.Background(), resident, folds["B"])
	if err != nil || len(after) != 3 || after[0].ID != folds["C"] || after[1].ID != folds["D"] || after[2].ID != folds["E"] {
		t.Fatalf("folds after B %+v %v", after, err)
	}
	rows, err := s.db.Query("EXPLAIN QUERY PLAN "+residentFoldsAfterQuery, resident, folds["B"])
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err = rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if want := []string{"SEARCH summaries USING INDEX summaries_conversation (conversation_id=? AND id>?)"}; !reflect.DeepEqual(plan, want) {
		t.Fatalf("plan %q", plan)
	}
}

func TestTimedRangeAndHistoryWalk(t *testing.T) {
	ctx := context.Background()
	s, _ := openTestStore(t)
	id, err := s.CreateResident(ctx)
	if err != nil {
		t.Fatal(err)
	}
	run, _ := residentRun(t, s, id, true, "", localOwner)
	finish(t, s, run, "final")
	var final int64
	if err = s.db.QueryRow("SELECT final_message_id FROM runs WHERE id=?", run).Scan(&final); err != nil {
		t.Fatal(err)
	}
	next, reply := residentRun(t, s, id, true, "", Source{Kind: "owner", Via: "local", ReplyTo: "f:" + strconv.FormatInt(final, 10)})
	finish(t, s, next, "")
	image := json.RawMessage(`[{"mimeType":"image/png","data":"` + strings.Repeat("A", walkPageBytes/2) + `"}]`)
	batch := []Message{{Role: "user", Text: "pictures", Images: image}, {Role: "user", Text: "more", Images: image}, {Role: "assistant", Text: "seen", ProviderData: json.RawMessage(`{"p":1}`)}}
	for i := range walkPageRows + 5 {
		batch = append(batch, Message{Role: "user", Text: strconv.Itoa(i)})
	}
	ids, err := s.AppendBatch(ctx, id, batch)
	if err != nil {
		t.Fatal(err)
	}
	all, err := s.TimedMessagesFrom(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}

	var from int
	for all[from].ID != reply {
		from++
	}
	through := len(all) - len(ids) + 2
	got, err := s.TimedRange(ctx, id, reply, ids[2])
	if err != nil || !reflect.DeepEqual(got, all[from:through+1]) || got[0].CreatedNS == 0 || got[0].Reply == nil || got[0].Reply.Text != "final" {
		t.Fatalf("range of %d rows %v", len(got), err)
	}
	if got, err = s.TimedRange(ctx, id, ids[1], ids[0]); err != nil || len(got) != 0 {
		t.Fatalf("empty range of %d rows %v", len(got), err)
	}
	if _, err = s.TimedRange(ctx, "missing", 0, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}

	var walked []Message
	var sizes []int
	err = s.WalkResidentHistory(ctx, id, reply, func(page []Message) error {
		if len(walked) == 0 {
			if _, err := s.AppendBatch(ctx, id, []Message{{Role: "user", Text: "late"}}); err != nil {
				return err
			}
		}
		walked = append(walked, page...)
		sizes = append(sizes, len(page))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	want := all[from:]
	for i := range want {
		want[i].ProviderData = nil
	}
	if !reflect.DeepEqual(walked, want) {
		t.Fatalf("walk differs from the timed read")
	}
	// The first page ends at the second image, which reaches the byte budget.
	first := through - from
	if !reflect.DeepEqual(sizes, []int{first, walkPageRows, len(want) - first - walkPageRows}) {
		t.Fatalf("page sizes %v", sizes)
	}
	stop := errors.New("stop")
	calls := 0
	if err = s.WalkResidentHistory(ctx, id, 0, func([]Message) error { calls++; return stop }); err != stop || calls != 1 {
		t.Fatalf("visit error %v after %d calls", err, calls)
	}
	if err = s.WalkResidentHistory(ctx, "missing", 0, func([]Message) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing conversation: %v", err)
	}
}
