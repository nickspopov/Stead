package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type listColumn struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Options struct {
		Choices []struct {
			Value string `json:"value"`
			Label string `json:"label"`
		} `json:"choices"`
	} `json:"options"`
}

type columnInfo struct {
	ID      string   `json:"id"`
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Choices []string `json:"choices,omitempty"`
}

// columnInfos keeps column IDs within the result budget: names and choice labels are clipped,
// and columns that no longer fit are dropped with truncated set.
func columnInfos(schema []listColumn) ([]columnInfo, bool) {
	b := budget{}
	out := []columnInfo{}
	for _, c := range schema {
		info := columnInfo{ID: c.ID, Key: clipBytes(c.Key, 200), Name: clipBytes(c.Name, 200), Type: c.Type}
		for _, choice := range c.Options.Choices {
			info.Choices = append(info.Choices, clipBytes(choice.Label, 200))
		}
		if !b.fits(info) {
			break
		}
		out = append(out, info)
	}
	return out, b.truncated
}

type listMeta struct {
	Title        string `json:"title"`
	Name         string `json:"name"`
	ListMetadata struct {
		Schema []listColumn `json:"schema"`
	} `json:"list_metadata"`
}

func (s *Service) listMeta(ctx context.Context, listID string) (listMeta, error) {
	out, err := s.slackCall(ctx, "slackLists.items.list", map[string]any{"list_id": listID, "limit": 1, "include_list": true})
	if err != nil {
		return listMeta{}, err
	}
	return field[listMeta](out, "list"), nil
}

func (s *Service) listInfoCall(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		ListID string `json:"list_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	meta, err := s.listMeta(ctx, a.ListID)
	if err != nil {
		return nil, err
	}
	columns, truncated := columnInfos(meta.ListMetadata.Schema)
	return map[string]any{"list_id": a.ListID, "title": clipBytes(meta.Title, textBytes), "columns": columns, "truncated": truncated}, nil
}

func (s *Service) listItems(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	a := struct {
		ListID string `json:"list_id"`
		Limit  int
		Cursor string
	}{Limit: 100}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	payload := map[string]any{"list_id": a.ListID, "limit": a.Limit}
	if a.Cursor != "" {
		payload["cursor"] = a.Cursor
	}
	out, err := s.slackCall(ctx, "slackLists.items.list", payload)
	if err != nil {
		return nil, err
	}
	type rawItem struct {
		ID             string `json:"id"`
		ParentRecordID string `json:"parent_record_id"`
		Fields         []struct {
			Key      string          `json:"key"`
			ColumnID string          `json:"column_id"`
			Text     string          `json:"text"`
			Value    json.RawMessage `json:"value"`
		} `json:"fields"`
	}
	b := budget{}
	items := []map[string]any{}
	for _, raw := range field[[]rawItem](out, "items") {
		item := map[string]any{"id": raw.ID}
		if raw.ParentRecordID != "" {
			item["parent_item_id"] = raw.ParentRecordID
		}
		for _, f := range raw.Fields {
			key := f.Key
			if key == "" {
				key = f.ColumnID
			}
			var value any
			if f.Text != "" {
				value = clipBytes(f.Text, textBytes)
			} else if json.Unmarshal(f.Value, &value) == nil {
				if text, ok := value.(string); ok {
					value = clipBytes(text, textBytes)
				}
			}
			item[key] = value
		}
		if !b.fits(item) {
			break
		}
		items = append(items, item)
	}
	result := map[string]any{"list_id": a.ListID, "items": items, "truncated": b.truncated}
	if cursor := nextCursor(out); cursor != "" && !b.truncated {
		result["next_cursor"] = cursor
	}
	return result, nil
}

func (s *Service) listCreate(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	a := struct {
		Name    string
		Todo    bool
		Columns []json.RawMessage
	}{Todo: true}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	payload := map[string]any{"name": a.Name, "todo_mode": a.Todo}
	if len(a.Columns) > 0 {
		payload["schema"] = a.Columns
	}
	out, err := s.slackCall(ctx, "slackLists.create", payload)
	if err != nil {
		return nil, err
	}
	meta := field[struct {
		Schema []listColumn `json:"schema"`
	}](out, "list_metadata")
	columns, truncated := columnInfos(meta.Schema)
	return map[string]any{"list_id": field[string](out, "list_id"), "columns": columns, "truncated": truncated}, nil
}

func stringList(v any) ([]string, bool) {
	switch v := v.(type) {
	case string:
		return []string{v}, true
	case []any:
		out := make([]string, len(v))
		for i, x := range v {
			s, ok := x.(string)
			if !ok {
				return nil, false
			}
			out[i] = s
		}
		return out, true
	}
	return nil, false
}

// cells turns {column key, ID or name: plain value} into typed List cells using the list schema.
func cells(schema []listColumn, fields map[string]any) ([]map[string]any, error) {
	if len(fields) == 0 {
		return nil, errors.New("fields required")
	}
	var out []map[string]any
	for key, value := range fields {
		var col *listColumn
		for i := range schema {
			if schema[i].Key == key || schema[i].ID == key || strings.EqualFold(schema[i].Name, key) {
				col = &schema[i]
				break
			}
		}
		if col == nil {
			return nil, fmt.Errorf("unknown column %q; see slack.list_info", key)
		}
		cell := map[string]any{"column_id": col.ID}
		bad := fmt.Errorf("column %q (%s) cannot take %v", key, col.Type, value)
		switch col.Type {
		case "text", "rich_text":
			text, ok := value.(string)
			if !ok {
				return nil, bad
			}
			cell["rich_text"] = []any{map[string]any{"type": "rich_text", "elements": []any{map[string]any{"type": "rich_text_section", "elements": []any{map[string]any{"type": "text", "text": text}}}}}}
		case "checkbox", "completed", "todo_completed":
			done, ok := value.(bool)
			if !ok {
				return nil, bad
			}
			cell["checkbox"] = done
		case "number", "rating":
			n, ok := value.(float64)
			if !ok {
				return nil, bad
			}
			cell[col.Type] = []float64{n}
		case "select", "multi_select":
			values, ok := stringList(value)
			if !ok {
				return nil, bad
			}
			for i, v := range values {
				for _, choice := range col.Options.Choices {
					if strings.EqualFold(choice.Label, v) {
						values[i] = choice.Value
					}
				}
			}
			cell["select"] = values
		default:
			kind := map[string]string{"user": "user", "assignee": "user", "todo_assignee": "user", "date": "date", "due_date": "date", "todo_due_date": "date", "email": "email", "phone": "phone", "channel": "channel", "attachment": "attachment", "message": "message"}[col.Type]
			if kind == "" {
				return nil, fmt.Errorf("column %q has unsupported type %s", key, col.Type)
			}
			values, ok := stringList(value)
			if !ok {
				return nil, bad
			}
			cell[kind] = values
		}
		out = append(out, cell)
	}
	return out, nil
}

func (s *Service) listAdd(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		ListID       string `json:"list_id"`
		Fields       map[string]any
		ParentItemID string `json:"parent_item_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	meta, err := s.listMeta(ctx, a.ListID)
	if err != nil {
		return nil, err
	}
	initial, err := cells(meta.ListMetadata.Schema, a.Fields)
	if err != nil {
		return nil, err
	}
	payload := map[string]any{"list_id": a.ListID, "initial_fields": initial}
	if a.ParentItemID != "" {
		payload["parent_item_id"] = a.ParentItemID
	}
	out, err := s.slackCall(ctx, "slackLists.items.create", payload)
	if err != nil {
		return nil, err
	}
	return map[string]any{"list_id": a.ListID, "item_id": field[struct {
		ID string `json:"id"`
	}](out, "item").ID}, nil
}

func (s *Service) listUpdate(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		ListID string `json:"list_id"`
		ItemID string `json:"item_id"`
		Fields map[string]any
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	meta, err := s.listMeta(ctx, a.ListID)
	if err != nil {
		return nil, err
	}
	update, err := cells(meta.ListMetadata.Schema, a.Fields)
	if err != nil {
		return nil, err
	}
	for _, cell := range update {
		cell["row_id"] = a.ItemID
	}
	if _, err := s.slackCall(ctx, "slackLists.items.update", map[string]any{"list_id": a.ListID, "cells": update}); err != nil {
		return nil, err
	}
	return map[string]any{"list_id": a.ListID, "item_id": a.ItemID, "updated": true}, nil
}

func (s *Service) listDeleteItem(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		ListID string `json:"list_id"`
		ItemID string `json:"item_id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "slackLists.items.delete", map[string]any{"list_id": a.ListID, "id": a.ItemID}); err != nil {
		return nil, err
	}
	return map[string]any{"list_id": a.ListID, "item_id": a.ItemID, "deleted": true}, nil
}

func (s *Service) listShare(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		ListID          string `json:"list_id"`
		Access          string
		Channels, Users []string
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	payload := map[string]any{"list_id": a.ListID}
	if err := s.shareTargets(ctx, payload, a.Access, a.Channels, a.Users); err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "slackLists.access.set", payload); err != nil {
		return nil, err
	}
	return map[string]any{"list_id": a.ListID, "access": a.Access, "ok": true}, nil
}
