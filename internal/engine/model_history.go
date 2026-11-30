package engine

import (
	"encoding/json"
	"errors"
)

// Foreign provider envelopes are retained in storage, never sent to another model.
// Canonical text and tool records remain the portable history projection.
func projectProviderData(raw json.RawMessage, providerName, modelName string) (json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var envelope struct {
		Version  int             `json:"version"`
		Provider string          `json:"provider"`
		Model    string          `json:"model"`
		Message  json.RawMessage `json:"message"`
	}
	if json.Unmarshal(raw, &envelope) != nil || envelope.Version != 1 || envelope.Provider == "" || envelope.Model == "" {
		return nil, errors.New("invalid persisted provider metadata")
	}
	var message struct {
		Role       string            `json:"role"`
		Provider   string            `json:"provider"`
		Model      string            `json:"model"`
		API        string            `json:"api"`
		Content    []json.RawMessage `json:"content"`
		StopReason string            `json:"stopReason"`
	}
	if json.Unmarshal(envelope.Message, &message) != nil || message.Role != "assistant" || message.Provider != envelope.Provider || message.Model != envelope.Model || message.API == "" || message.Content == nil || (message.StopReason != "stop" && message.StopReason != "toolUse") {
		return nil, errors.New("invalid persisted provider envelope")
	}
	if envelope.Provider != providerName || envelope.Model != modelName {
		return nil, nil
	}
	return raw, nil
}
