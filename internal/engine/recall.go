package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/store"
)

// recallCapability reads conversation history. A memory none subagent may
// search and read only its own conversation; other rows read as missing.
func (e *Engine) recallCapability(ctx context.Context, id, method string, args json.RawMessage) (json.RawMessage, error) {
	var a struct {
		Query        string          `json:"query"`
		Scope        string          `json:"scope"`
		Limit        *int            `json:"limit"`
		MessageID    int64           `json:"message_id"`
		Through      int64           `json:"through"`
		Before       int             `json:"before"`
		After        int             `json:"after"`
		Offset       int             `json:"offset"`
		MaxBytes     *int            `json:"max_bytes"`
		Conversation string          `json:"conversation"`
		Source       json.RawMessage `json:"source"`
		FromID       int64           `json:"from_id"`
		CaseFold     bool            `json:"casefold"`
		Page         bool            `json:"page"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return nil, argumentError{err}
	}
	own, err := e.memoryNone(ctx, id)
	if err != nil {
		return nil, err
	}
	var value any
	switch method {
	case "recall.search":
		only := ""
		switch a.Scope {
		case "", "all":
			if own {
				return nil, errors.New(`recall.search: this subagent runs with memory none; use scope="here"`)
			}
		case "here":
			only = id
		default:
			return nil, errors.New(`recall.search: scope must be "all" or "here"`)
		}
		var source store.RecallSourceFilter
		source, err = recallSourceFilter(a.Source)
		if err != nil {
			return nil, err
		}
		var page store.RecallHitPage
		page, err = e.Store.RecallSearchPage(ctx, store.RecallSearchQuery{Query: a.Query, Only: only, Here: id, Source: source, From: a.FromID, Through: a.Through, CaseFold: a.CaseFold, Page: a.Page, Limit: intOr(a.Limit, 10)})
		value = page
		if !a.Page {
			value = page.Hits
		}
	case "recall.read":
		only := ""
		if own {
			only = id
		}
		value, err = e.Store.RecallRead(ctx, only, a.MessageID, a.Through, a.Before, a.After, a.Offset, intOr(a.MaxBytes, store.DefaultRecallBytes))
		if own && errors.Is(err, store.ErrNotFound) {
			err = fmt.Errorf("recall.read: message %d is not in this conversation; this subagent runs with memory none and reads only its own: %w", a.MessageID, err)
		}
	case "recall.image":
		only := ""
		if own {
			only = id
		}
		value, err = e.recallImage(ctx, only, args)
		if own && errors.Is(err, store.ErrNotFound) {
			err = fmt.Errorf("recall.image: this subagent runs with memory none and reads only its own conversation: %w", err)
		}
	case "recall.summaries":
		var page struct {
			From  int64  `json:"from"`
			Since string `json:"since"`
			Until string `json:"until"`
			Level *int   `json:"level"`
		}
		if err := json.Unmarshal(args, &page); err != nil {
			return nil, argumentError{err}
		}
		conversation := a.Conversation
		if conversation == "" {
			conversation = id
		}
		if own && conversation != id {
			return nil, errors.New("recall.summaries: this subagent runs with memory none and reads only its own conversation")
		}
		if page.Since == "" && page.Until == "" && page.Level == nil {
			value, err = e.Store.Summaries(ctx, conversation, page.From, a.Offset, intOr(a.MaxBytes, store.MaxRecallBytes))
			break
		}
		var period store.SummaryPeriod
		if period, err = summaryPeriod(page.Since, page.Until, page.Level); err != nil {
			return nil, err
		}
		value, err = e.Store.FoldPeriod(ctx, conversation, period, page.From, a.Offset, intOr(a.MaxBytes, store.MaxRecallBytes))
	default:
		return nil, fmt.Errorf("unknown capability %q", method)
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(value)
}

// recalledImage names an image of history that a cell shows again; the cell's
// result keeps it, so the copy never reads as something new.
type recalledImage struct {
	MessageID int64    `json:"message_id"`
	Index     int      `json:"index"`
	Of        int      `json:"of"`
	Role      string   `json:"role"`
	Kind      string   `json:"kind"`
	MIME      string   `json:"mime_type"`
	Seconds   *float64 `json:"frame_seconds,omitempty"`
}

// recallImage attaches one stored image to the running cell. It reads history
// only: a video frame is shown as the still it is, and nothing is uploaded or
// fetched again.
func (e *Engine) recallImage(ctx context.Context, only string, args json.RawMessage) (recalledImage, error) {
	var a struct {
		MessageID int64 `json:"message_id"`
		Index     *int  `json:"index"`
	}
	if err := strictHarnessJSON(args, &a); err != nil {
		return recalledImage{}, argumentError{err}
	}
	m, err := e.Store.RecallMedia(ctx, only, a.MessageID)
	if err != nil {
		return recalledImage{}, err
	}
	capture, err := imageCapture(ctx)
	if err != nil {
		return recalledImage{}, err
	}
	var images []map[string]string
	if len(m.Images) > 0 {
		if err := json.Unmarshal(m.Images, &images); err != nil {
			return recalledImage{}, fmt.Errorf("recall.image: message %d: %w", m.ID, err)
		}
	}
	if len(images) == 0 {
		return recalledImage{}, fmt.Errorf("recall.image: message %d has no images", m.ID)
	}
	index := intOr(a.Index, 1)
	if index < 1 || index > len(images) {
		return recalledImage{}, fmt.Errorf("recall.image: message %d has images 1 to %d", m.ID, len(images))
	}
	image := images[index-1]
	out := recalledImage{MessageID: m.ID, Index: index, Of: len(images), Role: m.Role, Kind: "image", MIME: image["mimeType"]}
	if video, times := contextmanager.VideoFrames(m, len(images)); video != "" {
		out.Kind, out.Seconds = "video_frame", &times[index-1]
	}
	if err := captureEncodedImages(ctx, []map[string]string{image}); err != nil {
		return recalledImage{}, err
	}
	capture.mu.Lock()
	capture.recalled = append(capture.recalled, out)
	capture.mu.Unlock()
	return out, nil
}

// summaryPeriod decodes recall.summaries' optional RFC3339 bounds and level.
func summaryPeriod(since, until string, level *int) (store.SummaryPeriod, error) {
	var p store.SummaryPeriod
	for _, bound := range []struct {
		name, text string
		ns         *int64
	}{{"since", since, &p.SinceNS}, {"until", until, &p.UntilNS}} {
		if bound.text == "" {
			continue
		}
		t, err := time.Parse(time.RFC3339, bound.text)
		if err != nil || t.UnixNano() <= 0 {
			return p, fmt.Errorf("recall.summaries: %s must be an RFC3339 time after 1970, like 2026-03-01T00:00:00Z", bound.name)
		}
		*bound.ns = t.UnixNano()
	}
	if p.UntilNS != 0 && p.UntilNS <= p.SinceNS {
		return p, errors.New("recall.summaries: until must be later than since")
	}
	if level != nil {
		if *level < 1 {
			return p, errors.New("recall.summaries: level must be a positive integer; omit it for every level")
		}
		p.Level = *level
	}
	return p, nil
}

// recallSourceFilter decodes a supplied recall.search source: an object of
// known keys with non-empty string values. Omitted means no filter.
func recallSourceFilter(raw json.RawMessage) (store.RecallSourceFilter, error) {
	var filter store.RecallSourceFilter
	if raw == nil {
		return filter, nil
	}
	var fields map[string]*string
	if err := json.Unmarshal(raw, &fields); err != nil || len(fields) == 0 {
		return filter, errors.New("recall.search: source must be an object with at least one of kind, via, id, relation")
	}
	for key, value := range fields {
		if value == nil || *value == "" {
			return filter, fmt.Errorf("recall.search: source %s must be a non-empty string; omit it to match any", key)
		}
		switch key {
		case "kind":
			filter.Kind = *value
		case "via":
			filter.Via = *value
		case "id":
			filter.ID = *value
		case "relation":
			filter.Relation = *value
		default:
			return filter, fmt.Errorf("recall.search: unknown source key %q; use kind, via, id or relation", key)
		}
	}
	return filter, nil
}
