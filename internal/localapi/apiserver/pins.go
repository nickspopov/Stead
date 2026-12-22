package apiserver

import (
	"context"
	"io"
	"net/http"

	"github.com/nickspopov/stead/internal/host"
	"github.com/nickspopov/stead/internal/localapi"
)

func (s *server) pin(ctx context.Context, command localapi.Command, payload io.Reader) (localapi.Receipt, error) {
	var p localapi.PinPayload
	if err := decodeStrict(payload, &p); err != nil {
		return localapi.Receipt{}, err
	}
	return receipt(s.Host.PinConversation(ctx, host.PinRequest{RequestID: command.RequestID, ConversationID: command.ConversationID, Pinned: p.Pinned}))
}

// importPins is POST …/pins/import (localapi.PinImport).
func (s *server) importPins(w http.ResponseWriter, r *http.Request) error {
	var pins localapi.PinImport
	if err := decodeStrict(r.Body, &pins); err != nil {
		return err
	}
	if len(pins.ConversationIDs) > localapi.MaxImportedPins {
		return invalid("conversation_ids must list at most %d ids", localapi.MaxImportedPins)
	}
	if err := s.Host.ImportPins(r.Context(), pins.ConversationIDs); err != nil {
		return hostError(err)
	}
	return writeJSON(w, http.StatusOK, struct{}{})
}
