package slack

import (
	"context"
	"encoding/json"
	"errors"
)

func markdownContent(md string) map[string]any {
	return map[string]any{"type": "markdown", "markdown": md}
}

func (s *Service) canvasRead(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		CanvasID string `json:"canvas_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	out, err := s.slackCall(ctx, "canvases.getContent", map[string]any{"canvas_id": a.CanvasID, "content_type": "markdown"})
	if err != nil {
		return nil, err
	}
	markdown, truncated := clipEncoded(field[string](out, "content"), resultBudget)
	return map[string]any{"canvas_id": a.CanvasID, "markdown": markdown, "truncated": truncated}, nil
}

func (s *Service) canvasSections(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		CanvasID     string   `json:"canvas_id"`
		ContainsText string   `json:"contains_text"`
		SectionTypes []string `json:"section_types"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	criteria := map[string]any{}
	if a.ContainsText != "" {
		criteria["contains_text"] = a.ContainsText
	}
	if len(a.SectionTypes) > 0 {
		criteria["section_types"] = a.SectionTypes
	}
	if len(criteria) == 0 {
		return nil, errors.New("contains_text or section_types required")
	}
	out, err := s.slackCall(ctx, "canvases.sections.lookup", map[string]any{"canvas_id": a.CanvasID, "criteria": criteria})
	if err != nil {
		return nil, err
	}
	b := budget{}
	ids := []string{}
	for _, section := range field[[]struct {
		ID string `json:"id"`
	}](out, "sections") {
		if !b.fits(section.ID) {
			break
		}
		ids = append(ids, section.ID)
	}
	return map[string]any{"canvas_id": a.CanvasID, "section_ids": ids, "truncated": b.truncated}, nil
}

func (s *Service) canvasCreate(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Title, Markdown, Channel string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	payload := map[string]any{"title": a.Title, "document_content": markdownContent(a.Markdown)}
	method := "canvases.create"
	if a.Channel != "" {
		channel, err := s.resolveChannel(ctx, a.Channel)
		if err != nil {
			return nil, err
		}
		payload["channel_id"] = channel
		method = "conversations.canvases.create"
	}
	out, err := s.slackCall(ctx, method, payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{"canvas_id": field[string](out, "canvas_id")}, nil
}

var canvasOperations = map[string]bool{"insert_at_start": true, "insert_at_end": true, "insert_before": true, "insert_after": true, "replace": true, "delete": true, "rename": true}

func (s *Service) canvasEdit(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		CanvasID  string `json:"canvas_id"`
		Operation string
		Markdown  *string
		SectionID string `json:"section_id"`
		Title     string
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if !canvasOperations[a.Operation] {
		return nil, errors.New("operation must be insert_at_start, insert_at_end, insert_before, insert_after, replace, delete or rename")
	}
	change := map[string]any{"operation": a.Operation}
	if a.Markdown != nil {
		change["document_content"] = markdownContent(*a.Markdown)
	}
	if a.SectionID != "" {
		change["section_id"] = a.SectionID
	}
	if a.Title != "" {
		change["title_content"] = markdownContent(a.Title)
	}
	if _, err := s.slackCall(ctx, "canvases.edit", map[string]any{"canvas_id": a.CanvasID, "changes": []any{change}}); err != nil {
		return nil, err
	}
	return map[string]any{"canvas_id": a.CanvasID, "operation": a.Operation, "ok": true}, nil
}

func (s *Service) canvasShare(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		CanvasID        string `json:"canvas_id"`
		Access          string
		Channels, Users []string
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	payload := map[string]any{"canvas_id": a.CanvasID}
	if err := s.shareTargets(ctx, payload, a.Access, a.Channels, a.Users); err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "canvases.access.set", payload); err != nil {
		return nil, err
	}
	return map[string]any{"canvas_id": a.CanvasID, "access": a.Access, "ok": true}, nil
}

func (s *Service) canvasDelete(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		CanvasID string `json:"canvas_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "canvases.delete", map[string]any{"canvas_id": a.CanvasID}); err != nil {
		return nil, err
	}
	return map[string]any{"canvas_id": a.CanvasID, "deleted": true}, nil
}
