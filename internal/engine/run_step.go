package engine

import (
	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/store"
)

func (t *turn) projectHistory(history []store.Message) ([]provider.Message, error) {
	messages := make([]provider.Message, len(history))
	for i, m := range history {
		native, projectionErr := projectProviderData(m.ProviderData, t.config.Provider, t.config.Model)
		if projectionErr != nil {
			return nil, projectionErr
		}
		projected, mediaErr := projectHistoryMedia(t.config, m)
		if mediaErr != nil {
			return nil, mediaErr
		}
		text, images, audio := projected.Text, projected.Images, projected.Audio
		if m.Role == "user" {
			text += contextmanager.OwnerNotes(m)
		}
		messages[i] = provider.Message{Role: m.Role, Text: text, ToolCallID: m.ToolCallID, ToolName: m.ToolName, Arguments: m.Arguments, ProviderData: native, Images: images, Audio: audio,
			Owner: m.Role == "user" && contextmanager.FromOwner(m.Source)}
	}
	return messages, nil
}
