package context

import (
	"context"

	"github.com/nickspopov/stead/internal/store"
)

func (f *fakeState) TimedRange(ctx context.Context, id string, first, last int64) ([]store.Message, error) {
	rows, err := f.TimedMessagesFrom(ctx, id, first)
	for i, r := range rows {
		if r.ID > last {
			return rows[:i], err
		}
	}
	return rows, err
}
func (f *fakeState) ResidentFolds(ctx context.Context, id string) ([]store.SummaryRecord, error) {
	var out []store.SummaryRecord
	for _, r := range f.summaries {
		if r.ConversationID == id && r.Level >= 1 {
			out = append(out, r)
		}
	}
	return out, ctx.Err()
}
func (f *fakeState) WalkResidentHistory(ctx context.Context, id string, first int64, visit func([]store.Message) error) error {
	rows, err := f.TimedMessagesFrom(ctx, id, first)
	if err != nil {
		return err
	}
	return visit(rows)
}
func (f *fakeState) ResidentFoldsAfter(ctx context.Context, id string, after int64) ([]store.SummaryRecord, error) {
	folds, err := f.ResidentFolds(ctx, id)
	var out []store.SummaryRecord
	for _, r := range folds {
		if r.ID > after {
			out = append(out, r)
		}
	}
	return out, err
}

func (f *fakeState) TimedRangeWithout(ctx context.Context, id string, first, last int64, _ []int64) ([]store.Message, error) {
	return f.TimedRange(ctx, id, first, last)
}
