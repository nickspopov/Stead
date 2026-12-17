package context

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/store"
)

func addFolds(t *testing.T, s *meteredStore, id string, ranges ...[3]int64) []store.SummaryRecord {
	t.Helper()
	var out []store.SummaryRecord
	for _, r := range ranges {
		record, err := s.AddFold(context.Background(), store.SummaryRecord{ConversationID: id, Level: int(r[0]), FromID: r[1], ThroughID: r[2], Text: "I did it.", CreatedNS: 1}, 1)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, record)
	}
	return out
}

func messageIDs(messages []store.Message) []int64 {
	ids := make([]int64, len(messages))
	for i, msg := range messages {
		ids[i] = msg.ID
	}
	return ids
}

// The production layout takes the highest record at each start, whether the
// records cover the protected head from the first message or begin after an
// older head, reads only the history after them, and refuses a gap.
func TestProductionLayoutRebuildsPreparedRoots(t *testing.T) {

	s, id, ids := residentStore(t, 12)
	m := residentManager(t, s, nil)
	if l, err := productionFixture(t, m, id, ids[1]); err != nil || l.folds != nil || l.through != ids[1] || !reflect.DeepEqual(messageIDs(l.active), ids[2:]) {
		t.Fatalf("no records: %+v, %v", l, err)
	}
	f := addFolds(t, s, id, [3]int64{1, ids[0], ids[1]}, [3]int64{1, ids[2], ids[3]}, [3]int64{1, ids[4], ids[5]}, [3]int64{1, ids[6], ids[10]}, [3]int64{2, ids[0], ids[3]})
	s.froms = nil
	l, err := productionFixture(t, m, id, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	if got := foldIDs(l.folds); !reflect.DeepEqual(got, []int64{f[2].ID, f[3].ID}) || l.through != ids[10] || !reflect.DeepEqual(messageIDs(l.active), ids[11:]) {
		t.Fatalf("roots %v through %d active %v", got, l.through, messageIDs(l.active))
	}
	if s.full != 0 {
		t.Fatalf("history reads from %v, %d full", s.froms, s.full)
	}
	addFolds(t, s, id, [3]int64{1, ids[13], ids[14]})
	if _, err = productionFixture(t, m, id, ids[1]); err == nil || !strings.Contains(err.Error(), "uncovered") {
		t.Fatalf("gap accepted: %v", err)
	}

	s, id, ids = residentStore(t, 6)
	m = residentManager(t, s, nil)
	f = addFolds(t, s, id, [3]int64{1, ids[4], ids[5]})
	if l, err = productionFixture(t, m, id, ids[1]); err != nil || !reflect.DeepEqual(foldIDs(l.folds), []int64{f[0].ID}) || !reflect.DeepEqual(messageIDs(l.active), ids[6:]) {
		t.Fatalf("records after an older head: %+v, %v", l, err)
	}
}

// Production folds only after the head, one step per call; once no planned
// step remains, pressure merges and the stored roots rebuild the same layout.
func TestProduceAdvancesAndMergesUnderPressure(t *testing.T) {
	ctx := context.Background()
	s, id, ids := residentStore(t, 12)
	f := &fakeFolds{}
	m := residentManager(t, s, f.summarize)
	l, err := productionFixture(t, m, id, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	w := writer{m: m, id: id, cfg: residentConfig(), summarize: f.summarize, settings: residentSettings(), epoch: 1}
	call := func() (bool, error) { return true, nil }
	for steps := 0; ; steps++ {
		before := f.calls()
		changed, err := w.produce(ctx, &l, false, call)
		if err != nil {
			t.Fatal(err)
		}
		if !changed {
			break
		}
		if f.calls()-before != 1 || steps > 20 {
			t.Fatalf("step %d made %d calls", steps, f.calls()-before)
		}
	}
	if len(l.folds) < 2 || l.folds[0].FromID != ids[2] {
		t.Fatalf("folds %+v", l.folds)
	}
	before := len(l.active)
	if changed, err := w.produce(ctx, &l, true, call); err != nil || !changed || len(l.active) >= before {
		t.Fatalf("pressure: changed=%v err=%v held-back rows %d -> %d", changed, err, before, len(l.active))
	}
	rebuilt, err := productionFixture(t, m, id, ids[1])
	if err != nil || !reflect.DeepEqual(foldIDs(rebuilt.folds), foldIDs(l.folds)) || !reflect.DeepEqual(messageIDs(rebuilt.active), messageIDs(l.active)) {
		t.Fatalf("rebuilt %v, want %v: %v", foldIDs(rebuilt.folds), foldIDs(l.folds), err)
	}
}

func productionFixture(t *testing.T, m *Manager, id string, head int64) (layout, error) {
	t.Helper()
	x, err := m.sourceIndex(t.Context(), id, residentConfig())
	if err != nil {
		return layout{}, err
	}
	l, err := m.productionLayout(t.Context(), id, head, x, len(x.rows))

	return l, err
}

func foldIDs(folds []store.SummaryRecord) []int64 {
	var ids []int64
	for _, f := range folds {
		ids = append(ids, f.ID)
	}
	return ids
}
