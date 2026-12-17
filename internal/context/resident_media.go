package context

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"image"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/store"
)

// A video page stores native frames and optional WAV, not an additional
// video payload. Count each retained image once; the transcript is separate.
func residentMediaTokens(msg store.Message, cfg Config) (int, error) {
	total := 0
	if len(msg.Audio) > 0 {
		_, seconds, err := historyAudio(msg.Audio)
		if err != nil {
			return 0, err
		}
		total += seconds * audioTokensPerSecond
	}
	if len(msg.Images) == 0 {
		return total, nil
	}
	var images []struct {
		Data string `json:"data"`
		MIME string `json:"mimeType"`
	}
	if err := json.Unmarshal(msg.Images, &images); err != nil {
		return 0, err
	}
	for _, item := range images {
		switch item.MIME {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
		default:
			return 0, errors.New("invalid history image MIME")
		}
		data, err := base64.StdEncoding.Strict().DecodeString(item.Data)
		if err != nil || len(data) == 0 {
			return 0, errors.New("invalid history image data")
		}
		total += imageCost(data, cfg)
	}
	return total, nil
}

func imageCost(data []byte, cfg Config) int {
	dimensions, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || dimensions.Width < 1 || dimensions.Height < 1 || max(dimensions.Width, dimensions.Height) > hostfiles.MaxImageSide {
		return cfg.ImageTokens
	}
	return imageEstimate(cfg.Model, dimensions.Width, dimensions.Height, cfg.ImageTokens)
}
