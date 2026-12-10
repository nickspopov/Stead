package engine

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nickspopov/stead/internal/hostfiles"
	"github.com/nickspopov/stead/internal/input"
)

func pngOfSize(t *testing.T, width, height int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func longSide(t *testing.T, encoded string) int {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return max(cfg.Width, cfg.Height)
}

// Images stored before entry fitting heal when a request is built; an image
// that cannot be fitted becomes a line of text.
func TestHistoryImagesAreFittedForRequest(t *testing.T) {
	small := base64.StdEncoding.EncodeToString(pngOfSize(t, 2, 2))
	large := base64.StdEncoding.EncodeToString(pngOfSize(t, 3280, 1182))
	raw, _ := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": small}, {"mimeType": "image/png", "data": large}, {"mimeType": "image/png", "data": "bm90IGFuIGltYWdl"}})
	text, fitted, err := fitHistoryImages("look", raw)
	var images []map[string]string
	if err != nil || json.Unmarshal(fitted, &images) != nil || len(images) != 2 {
		t.Fatalf("fitted %s %v", fitted, err)
	}
	if images[0]["data"] != small || longSide(t, images[1]["data"]) != hostfiles.MaxImageSide {
		t.Fatal("images were not fitted to the side")
	}
	if !strings.HasPrefix(text, "look\n") || strings.Count(text, "image was left out") != 1 {
		t.Fatalf("text %q", text)
	}
	unchanged, _ := json.Marshal([]map[string]string{{"mimeType": "image/png", "data": small}})
	if text, same, err := fitHistoryImages("ok", unchanged); err != nil || text != "ok" || !bytes.Equal(same, unchanged) {
		t.Fatalf("fitting changed a row within limits: %q %s %v", text, same, err)
	}
	// Stored bytes already fit the request limit; a fitted image may not grow them.
	noisy := image.NewRGBA(image.Rect(0, 0, 2200, 1200))
	for i := range noisy.Pix {
		noisy.Pix[i] = byte(i * 7919 >> 3)
	}
	var tiny bytes.Buffer
	if err := jpeg.Encode(&tiny, noisy, &jpeg.Options{Quality: 1}); err != nil {
		t.Fatal(err)
	}
	grown, _ := json.Marshal([]map[string]string{{"mimeType": "image/jpeg", "data": base64.StdEncoding.EncodeToString(tiny.Bytes())}})
	if text, none, err := fitHistoryImages("", grown); err != nil || none != nil || !strings.Contains(text, "image was left out") {
		t.Fatalf("grown image was kept: %q %v", text, err)
	}
	if text, none, err := fitHistoryImages("plain", nil); err != nil || text != "plain" || none != nil {
		t.Fatalf("row without images: %q %s %v", text, none, err)
	}
}

func TestOwnerAndCellImagesAreFittedOnEntry(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wide.png")
	if err := os.WriteFile(path, pngOfSize(t, 3280, 1182), 0o600); err != nil {
		t.Fatal(err)
	}
	_, raw, _, _, err := prepareAttachments("see", []input.Attachment{{Name: "wide.png", MIME: "image/png", Path: path}})
	var images []map[string]string
	if err != nil || json.Unmarshal(raw, &images) != nil || len(images) != 1 || longSide(t, images[0]["data"]) != hostfiles.MaxImageSide {
		t.Fatalf("owner image %v", err)
	}
	e := &Engine{Models: toolImageCatalog()}
	capture := e.newCellImages(Config{Provider: "test", Model: "test"})
	if _, err := e.fileCapability(toolImageContext(capture), "images.attach", toolImageArgs(path)); err != nil {
		t.Fatal(err)
	}
	if len(capture.images) != 1 || longSide(t, capture.images[0]["data"]) != hostfiles.MaxImageSide || capture.images[0]["mimeType"] != "image/png" {
		t.Fatal("cell image was not fitted")
	}
}
