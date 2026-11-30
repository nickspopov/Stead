package mcp

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"unicode/utf8"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/nickspopov/stead/internal/hostfiles"
)

// CallResult preserves simultaneous structured and content results. Image bytes
// stay host-side; JSON contains only image metadata for the Python/model text.
type CallResult struct {
	StructuredContent any               `json:"structuredContent,omitempty"`
	Content           []any             `json:"content"`
	Images            []hostfiles.Image `json:"-"`
}

// Only declared tool-error text is user-facing. Transport/provider diagnostics
// stay fixed-message errors. Redact known credentials before bounding the text.
func toolFailure(res *sdk.CallToolResult, cred Credential) error {
	texts := []string{}
	for _, block := range res.Content {
		if text, ok := block.(*sdk.TextContent); ok {
			texts = append(texts, scrub(text.Text, cred))
		}
	}
	detail := strings.Join(texts, "\n")
	const maxDetail = 4096
	if len(detail) > maxDetail {
		detail = detail[:maxDetail]
		for !utf8.ValidString(detail) {
			detail = detail[:len(detail)-1]
		}
		detail += " [truncated]"
	}
	message := "server reported tool failure"
	if detail != "" {
		message += ": " + detail
	}
	return failure("McpToolError", message+"; remote tool ran, outcome unknown, do not retry writes")
}
func resultError() error {
	return failure("McpResultError", "remote tool already ran but returned invalid or oversized media; outcome unknown, do not retry writes")
}
func decodeCallResult(res *sdk.CallToolResult, cred Credential) (any, error) {
	out := &CallResult{StructuredContent: cleanValue(res.StructuredContent, cred), Content: []any{}}
	total := 0
	textOnly := true
	texts := []string{}
	for _, block := range res.Content {
		if text, ok := block.(*sdk.TextContent); ok {
			texts = append(texts, scrub(text.Text, cred))
		} else {
			textOnly = false
		}
		b, e := json.Marshal(block)
		if e != nil {
			return nil, resultError()
		}
		var v any
		if json.Unmarshal(b, &v) != nil {
			return nil, resultError()
		}
		v, e = extractMedia(v, out, &total)
		if e != nil {
			return nil, e
		}
		out.Content = append(out.Content, cleanValue(v, cred))
	}
	if len(out.Content) == 0 && res.StructuredContent != nil {
		return out.StructuredContent, nil
	}
	if res.StructuredContent == nil && textOnly {
		return strings.Join(texts, "\n"), nil
	}
	return out, nil
}
func extractMedia(v any, out *CallResult, total *int) (any, error) {
	switch x := v.(type) {
	case []any:
		for i, child := range x {
			next, e := extractMedia(child, out, total)
			if e != nil {
				return nil, e
			}
			x[i] = next
		}
		return x, nil
	case map[string]any:
		// ImageContent and image EmbeddedResource both carry base64 on the wire.
		imageBlock := x["type"] == "image"
		mime, _ := x["mimeType"].(string)
		blobImage := strings.HasPrefix(mime, "image/") && x["blob"] != nil
		if imageBlock || blobImage {
			key := "data"
			if blobImage {
				key = "blob"
			}
			raw, ok := x[key].(string)
			if !ok || mime == "" || len(raw) > base64.StdEncoding.EncodedLen(hostfiles.MaxImageBytes) {
				return nil, resultError()
			}
			data, e := base64.StdEncoding.Strict().DecodeString(raw)
			if e != nil {
				return nil, resultError()
			}
			image, e := hostfiles.ValidateImage(data, mime)
			if e != nil {
				return nil, resultError()
			}
			*total += len(data)
			if len(out.Images) >= 2 || *total > hostfiles.MaxImagesBytes {
				return nil, resultError()
			}
			index := len(out.Images)
			out.Images = append(out.Images, image)
			delete(x, key)
			x["imageIndex"] = index
			x["width"] = image.Width
			x["height"] = image.Height
			x["bytes"] = len(data)
		} else if x["type"] == "audio" || x["blob"] != nil {
			// Binary content without a native provider path is metadata, not base64 text.
			if raw, ok := x["data"].(string); ok {
				x["encodedBytes"] = len(raw)
				delete(x, "data")
			}
			if raw, ok := x["blob"].(string); ok {
				x["encodedBytes"] = len(raw)
				delete(x, "blob")
			}
			x["binaryOmitted"] = true
		}
		for key, child := range x {
			next, e := extractMedia(child, out, total)
			if e != nil {
				return nil, e
			}
			x[key] = next
		}
		return x, nil
	}
	return v, nil
}
