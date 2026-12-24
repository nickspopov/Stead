package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	mcpclient "github.com/nickspopov/stead/internal/mcp"
)

func (e *Engine) mcpCapability(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
	if e.MCP == nil {
		return nil, errors.New("MCP manager unavailable")
	}
	var a struct {
		ConnectionID     string         `json:"connection_id"`
		Server           string         `json:"server"`
		Tool             string         `json:"tool"`
		Query            string         `json:"query"`
		Limit            int            `json:"limit"`
		Cursor           string         `json:"cursor"`
		ConnectionStatus string         `json:"connection_status"`
		Arguments        map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, argumentError{err}
	}
	if a.ConnectionID == "" {
		a.ConnectionID = a.Server
	}
	var value any
	var err error
	switch method {
	case "mcp.list_plugins":
		value, err = e.MCP.ListPlugins(ctx, a.ConnectionStatus, a.Limit, a.Cursor)
	case "mcp.search_plugins":
		value, err = e.MCP.SearchPlugins(ctx, a.Query, a.Limit)
	case "mcp.list_connections":
		value, err = e.MCP.ListConnections(ctx, true)
	case "mcp.list_tools":
		value, err = e.MCP.ListTools(ctx, a.ConnectionID)
	case "mcp.describe_tool":
		value, err = e.MCP.DescribeTool(ctx, a.ConnectionID, a.Tool)
	case "mcp.search_tools":
		value, err = e.MCP.SearchTools(ctx, a.Query, a.ConnectionID, a.Limit)
	case "mcp.call_tool":
		value, err = e.MCP.CallTool(ctx, a.ConnectionID, a.Tool, a.Arguments)
	default:
		return nil, errors.New("unknown MCP operation")
	}
	if err != nil {
		return nil, err
	}
	data, marshalErr := json.Marshal(value)
	if marshalErr != nil {
		if method == "mcp.call_tool" {
			return nil, errors.New("MCP tool executed; result could not be encoded; remote effects may have occurred, do not retry writes")
		}
		return nil, errors.New("MCP discovery result could not be encoded")
	}
	saved := ""
	if len(data) > spillThreshold {
		if method != "mcp.call_tool" {
			return nil, errors.New("MCP discovery result exceeds the host bridge limit; no partial schemas returned; narrow search, lower catalog page size, or describe a specific tool")
		}
		spilled, err := e.spill(data, fmt.Sprintf("MCP tool already ran once; its %d-byte JSON result exceeds the %d-byte host bridge limit and was saved whole to result_file.path; load it with json.load. Do not repeat the call.", len(data), spillThreshold))
		if err != nil {
			return nil, fmt.Errorf("MCP tool already ran; its %d-byte result exceeds the host bridge limit and could not be saved: %v; remote effects may have occurred, do not repeat the call or retry writes", len(data), err)
		}
		saved = spilled.ResultFile.Path
		if data, err = json.Marshal(spilled); err != nil {
			return nil, err
		}
	}
	if result, ok := value.(*mcpclient.CallResult); ok && len(result.Images) > 0 {
		encoded := make([]map[string]string, 0, len(result.Images))
		for _, image := range result.Images {
			encoded = append(encoded, map[string]string{"mimeType": image.MIME, "data": base64.StdEncoding.EncodeToString(image.Data)})
		}
		if err := captureEncodedImages(ctx, encoded); err != nil {
			if saved != "" {
				return nil, fmt.Errorf("MCP remote tool already ran; result saved to %s but images could not be attached: %v; outcome unknown, do not retry writes", saved, err)
			}
			return nil, errors.New("MCP remote tool already ran; images could not be attached: " + err.Error() + "; outcome unknown, do not retry writes")
		}
	}
	return data, nil
}
func init() {
	registerCapabilities(
		Capability{"mcp.list_plugins", "List configured services and an owner-enabled public registry page; public entries are unverified and cannot dispatch.", map[string]string{"connection_status": "optional filter", "limit": "integer", "cursor": "string"}},
		Capability{"mcp.search_plugins", "Search configured and owner-enabled public service catalog, without connecting, installing or requesting permissions.", map[string]string{"query": "string", "limit": "integer"}},
		Capability{"mcp.list_connections", "List configured MCP connections with verified, pending, disabled or error status; failed rows are visible and credentials never returned.", map[string]string{}},
		Capability{"mcp.list_tools", "Get complete live tool inventory or visible discovery error.", map[string]string{"connection_id": "configured server ID"}},
		Capability{"mcp.describe_tool", "Inspect one live MCP tool schema before calling.", map[string]string{"connection_id": "server ID", "tool": "tool name"}},
		Capability{"mcp.search_tools", "Bounded live tool search; reports searched/unavailable/truncated scope.", map[string]string{"query": "string", "connection_id": "optional server ID", "limit": "integer"}},
		Capability{"mcp.call_tool", "Call configured MCP tool with exact data. Do not replay uncertain remote writes. A result over the host bridge limit is saved whole to a private file and returned as {result_file: {path, bytes}, note}; images still attach.", map[string]string{"connection_id": "server ID", "tool": "tool name", "arguments": "object matching tool input schema"}},
	)
}
