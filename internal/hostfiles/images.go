package hostfiles

import (
	"bytes"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"
)

const (
	MaxImageBytes  = 5 << 20
	MaxImagesBytes = 10 << 20
	MaxImagePixels = 25_000_000
	MaxImages      = 10
)

// Image carries actual validated encoded image bytes, not a text/base64
// substitute for provider-native image input. Data must not enter tool text.
type Image struct {
	Path   string `json:"path"`
	MIME   string `json:"mime"`
	Data   []byte `json:"-"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

// AttachImages validates the entire batch before returning any attachments.
// Decoders validate still images and the first frame of an animated GIF.
// Animated WebP is not supported by the WebP decoder and returns an error.
func AttachImages(paths ...string) ([]Image, error) {
	if len(paths) == 0 {
		return nil, fmt.Errorf("at least one image path is required")
	}
	if len(paths) > MaxImages {
		return nil, fmt.Errorf("at most %d images may be attached", MaxImages)
	}
	images := make([]Image, 0, len(paths))
	total := 0
	for _, path := range paths {
		data, _, err := readBytes(path, MaxImageBytes)
		if err != nil {
			return nil, err
		}
		total += len(data)
		if total > MaxImagesBytes {
			return nil, fmt.Errorf("images exceed %d-byte aggregate limit", MaxImagesBytes)
		}
		validated, err := ValidateImage(data, "")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		validated.Path = path
		images = append(images, validated)
	}
	return images, nil
}

// ValidateImage validates encoded image bytes and optional claimed canonical MIME.
// It is shared by local attachment and MCP response handling. It does not enforce
// the aggregate attachment budget; callers own their complete batch/cell budget.
// Returned Data aliases data, which callers must not mutate after validation.
func ValidateImage(data []byte, claimedMIME string) (Image, error) {
	if len(data) > MaxImageBytes {
		return Image{}, fmt.Errorf("image exceeds %d-byte limit", MaxImageBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("invalid or unsupported image: %w", err)
	}
	mime := ""
	switch format {
	case "png":
		mime = "image/png"
	case "jpeg":
		mime = "image/jpeg"
	case "gif":
		mime = "image/gif"
	case "webp":
		mime = "image/webp"
	default:
		return Image{}, fmt.Errorf("unsupported image format %q", format)
	}
	if claimedMIME != "" && claimedMIME != mime {
		return Image{}, fmt.Errorf("claimed MIME does not match decoded image format")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return Image{}, fmt.Errorf("image dimensions exceed %d-pixel limit", MaxImagePixels)
	}
	decoded, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("corrupt image: %w", err)
	}
	bounds := decoded.Bounds()
	if decodedFormat != format || bounds.Dx() > cfg.Width || bounds.Dy() > cfg.Height || (format != "gif" && (bounds.Dx() != cfg.Width || bounds.Dy() != cfg.Height)) {
		return Image{}, fmt.Errorf("inconsistent decoded image dimensions or format")
	}
	return Image{MIME: mime, Data: data, Width: cfg.Width, Height: cfg.Height}, nil
}
