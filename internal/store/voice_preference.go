package store

import (
	"context"
	"encoding/json"
)

const voiceNameKey = "voice.name"

func (s *Store) VoiceName(ctx context.Context) (string, error) {
	raw, err := s.GetState(ctx, voiceNameKey)
	if err != nil || raw == nil {
		return "", err
	}
	var name string
	err = json.Unmarshal(raw, &name)
	return name, err
}

func (s *Store) SetVoiceName(ctx context.Context, name string) error {
	raw, err := json.Marshal(name)
	if err != nil {
		return err
	}
	return s.PutState(ctx, voiceNameKey, raw)
}
