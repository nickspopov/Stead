package context

import (
	"context"
	"encoding/json"
	"sort"

	"github.com/nickspopov/stead/internal/context/resolution"
	"github.com/nickspopov/stead/internal/store"
)

// Only the costs and source coordinates of immutable rows survive a build.
// Never retain message text, native provider data or attachments in the index.
type sourceMetric struct {
	id, at                        int64
	before                        carry
	bytes, media, decoded, window int
	salience                      float64
	groupStart, request, opaque   bool
	// images, video, audio, tool and input describe the row's media and place
	// (mediaView), label is the size of the media's label. block counts the content blocks sent through this row, cut
	// those before the model response it belongs to: the results of one response
	// share it. (A group is no measure: it can span a run of silent calls.)
	images, label, block, cut int
	video, audio, tool, input bool
}

type residentIndex struct {
	conversation string
	model        string
	imageTokens  int
	limit        int
	rows         []sourceMetric
	pending      map[string]bool
	clock        carry
	folds        []resolution.Summary
	highFold     int64
}

func (x *residentIndex) add(rows []store.Message, cfg Config) error {
	shown := withEventTimes(rows, x.clock)
	for i, msg := range rows {
		weight, media, err := residentWeight(shown[i:i+1], cfg)
		if err != nil {
			return err
		}
		decoded, err := historyMediaBytes(rows[i : i+1])
		if err != nil {
			return err
		}
		boundary, err := advanceGroup(x.pending, msg)
		if err != nil {
			return err
		}
		r := sourceMetric{id: msg.ID, at: msg.CreatedNS, before: x.clock, bytes: weight - media, window: weight - media - len(shown[i].Text) + len(msg.Text), media: media, decoded: decoded, salience: residentSalience(msg), groupStart: len(x.rows) == 0 || boundary, tool: msg.Role == "tool", input: msg.Role == "user"}
		if decoded > 0 {
			var images []json.RawMessage
			if err := json.Unmarshal(msg.Images, &images); len(msg.Images) > 0 && err != nil {
				return err
			}
			video, _ := VideoFrames(msg, len(images))
			r.images, r.video, r.audio = len(images), video != "", len(msg.Audio) > 0
			r.label = len(mediaLabel(r))
		}
		if msg.Role == "user" && requester(msg.Source) != "" {
			r.request = true
			_, _, ok := requestBody(msg)
			r.opaque = !ok
		}
		x.place(&r)
		x.rows = append(x.rows, r)
		x.clock.see(msg)
	}
	return nil
}

func (x *residentIndex) position(id int64) int {
	return sort.Search(len(x.rows), func(i int) bool { return x.rows[i].id >= id })
}

// Resident builds are serialized by the conversation lock. A failed scan is
// discarded, so it cannot leave a partial packet in the next build.
func (m *Manager) sourceIndex(ctx context.Context, id string, cfg Config) (*residentIndex, error) {
	m.mu.Lock()
	x := m.indexes[id]
	m.mu.Unlock()
	limit, _, _ := thresholds(cfg)
	if x == nil || x.imageTokens != cfg.ImageTokens || x.model != cfg.Model || x.limit != limit {
		x = &residentIndex{conversation: id, model: cfg.Model, imageTokens: cfg.ImageTokens, limit: limit, pending: map[string]bool{}}
	}
	var first int64
	if len(x.rows) > 0 {
		first = x.rows[len(x.rows)-1].id + 1
	}
	err := m.state.WalkResidentHistory(ctx, id, first, func(rows []store.Message) error { return x.add(rows, cfg) })
	if err == nil {
		err = m.indexFolds(ctx, id, x)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err != nil {
		delete(m.indexes, id)
		return nil, err
	}
	if m.indexes == nil {
		m.indexes = map[string]*residentIndex{}
	}
	m.indexes[id] = x
	return x, nil
}

// Add only the records created since the last scan. Keep the coordinates
// of the top-level prepared records, not their potentially large texts.
func (m *Manager) indexFolds(ctx context.Context, id string, x *residentIndex) error {
	fresh, err := m.state.ResidentFoldsAfter(ctx, id, x.highFold)
	if err != nil || len(fresh) == 0 {
		return err
	}
	c := residentChoice{index: x, records: map[int64]resolution.Summary{}, times: map[int64]int64{}}
	for _, f := range fresh {
		if err := c.add(f); err != nil {
			return err
		}
		x.folds = append(x.folds, c.records[f.ID])
		x.highFold = max(x.highFold, f.ID)
	}
	sort.Slice(x.folds, func(i, j int) bool {
		a, b := x.folds[i], x.folds[j]
		if a.First == b.First {
			return a.Level > b.Level
		}
		return a.First < b.First
	})
	return nil
}
