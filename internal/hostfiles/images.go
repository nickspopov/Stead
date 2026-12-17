package hostfiles

import (
	"bytes"
	"fmt"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const (
	MaxImageBytes  = 5 << 20
	MaxImagesBytes = 10 << 20
	MaxImagePixels = 25_000_000
	MaxImages      = 10
	// MaxImageSide is the long side, in pixels, of an image a model receives.
	// Anthropic rejects images over 2000 px once a request holds more than 20
	// images and itself scales anything over 1568 px down.
	MaxImageSide = 1568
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
	validated, _, err := decodeImage(data, claimedMIME)
	return validated, err
}

func decodeImage(data []byte, claimedMIME string) (Image, image.Image, error) {
	if len(data) > MaxImageBytes {
		return Image{}, nil, fmt.Errorf("image exceeds %d-byte limit", MaxImageBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, nil, fmt.Errorf("invalid or unsupported image: %w", err)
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
		return Image{}, nil, fmt.Errorf("unsupported image format %q", format)
	}
	if claimedMIME != "" && claimedMIME != mime {
		return Image{}, nil, fmt.Errorf("claimed MIME does not match decoded image format")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > MaxImagePixels {
		return Image{}, nil, fmt.Errorf("image dimensions exceed %d-pixel limit", MaxImagePixels)
	}
	decoded, decodedFormat, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return Image{}, nil, fmt.Errorf("corrupt image: %w", err)
	}
	bounds := decoded.Bounds()
	if decodedFormat != format || bounds.Dx() > cfg.Width || bounds.Dy() > cfg.Height || (format != "gif" && (bounds.Dx() != cfg.Width || bounds.Dy() != cfg.Height)) {
		return Image{}, nil, fmt.Errorf("inconsistent decoded image dimensions or format")
	}
	return Image{MIME: mime, Data: data, Width: cfg.Width, Height: cfg.Height}, decoded, nil
}

// FitImage validates data as ValidateImage does and returns it with its MIME
// unchanged when the image's long side is at most MaxImageSide; otherwise it scales the image down to that side, keeping
// aspect ratio and format. WebP has no encoder here and becomes PNG; a GIF keeps
// its first frame, which must cover the canvas.
func FitImage(data []byte, claimedMIME string) ([]byte, string, error) {
	validated, source, err := decodeImage(data, claimedMIME)
	if err != nil {
		return nil, "", err
	}
	width, height := validated.Width, validated.Height
	if max(width, height) <= MaxImageSide {
		return data, validated.MIME, nil
	}
	if source.Bounds() != image.Rect(0, 0, width, height) {
		return nil, "", fmt.Errorf("cannot scale a GIF whose first frame does not cover its canvas")
	}
	if width >= height {
		width, height = MaxImageSide, max(1, (height*MaxImageSide+width/2)/width)
	} else {
		width, height = max(1, (width*MaxImageSide+height/2)/height), MaxImageSide
	}
	scaled := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.CatmullRom.Scale(scaled, scaled.Bounds(), source, source.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	mime := validated.MIME
	switch mime {
	case "image/jpeg":
		err = jpeg.Encode(&out, scaled, &jpeg.Options{Quality: 85})
	case "image/gif":
		err = gif.Encode(&out, scaled, nil)
	default:
		mime = "image/png"
		err = png.Encode(&out, scaled)
	}
	if err != nil {
		return nil, "", fmt.Errorf("encode scaled image: %w", err)
	}
	if out.Len() > MaxImageBytes {
		return nil, "", fmt.Errorf("scaled image exceeds %d-byte limit", MaxImageBytes)
	}
	return out.Bytes(), mime, nil
}

// HistoryImage returns a stored image ready for replay. Images are validated
// on entry. Only oversized legacy rows need a pixel decode. Never expand a
// payload beyond the original byte allowance; nil means omit the image.
func HistoryImage(data []byte, mime string) ([]byte, string, bool) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err == nil && max(cfg.Width, cfg.Height) <= MaxImageSide {
		return data, mime, false
	}
	fitted, kind, err := FitImage(data, "")
	if err != nil || len(fitted) > len(data) {
		return nil, "", true
	}
	return fitted, kind, true
}
