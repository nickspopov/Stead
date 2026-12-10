package hostfiles

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestFitImageScalesLongSideAndKeepsFormat(t *testing.T) {
	for _, c := range []struct {
		format                      string
		width, height, wantW, wantH int
	}{
		{"png", 3280, 1182, 1568, 565},
		{"jpeg", 1000, 4000, 392, 1568},
		{"gif", 2001, 2001, 1568, 1568},
	} {
		t.Run(c.format, func(t *testing.T) {
			source := image.NewRGBA(image.Rect(0, 0, c.width, c.height))
			var buf bytes.Buffer
			var err error
			switch c.format {
			case "png":
				err = png.Encode(&buf, source)
			case "jpeg":
				err = jpeg.Encode(&buf, source, nil)
			case "gif":
				err = gif.Encode(&buf, source, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			fitted, mime, err := FitImage(buf.Bytes(), "image/"+c.format)
			if err != nil || mime != "image/"+c.format {
				t.Fatalf("fit %q %v", mime, err)
			}
			cfg, format, err := image.DecodeConfig(bytes.NewReader(fitted))
			if err != nil || format != c.format || cfg.Width != c.wantW || cfg.Height != c.wantH {
				t.Fatalf("fitted %s %dx%d %v", format, cfg.Width, cfg.Height, err)
			}
		})
	}
}

func TestFitImageKeepsImagesWithinTheSideAndRejectsInvalid(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, MaxImageSide, 10))); err != nil {
		t.Fatal(err)
	}
	fitted, mime, err := FitImage(buf.Bytes(), "")
	if err != nil || mime != "image/png" || !bytes.Equal(fitted, buf.Bytes()) {
		t.Fatalf("image within the side changed: %q %v", mime, err)
	}
	if _, _, err = FitImage(buf.Bytes(), "image/jpeg"); err == nil {
		t.Fatal("accepted a MIME mismatch")
	}
	if _, _, err = FitImage([]byte("not an image"), ""); err == nil {
		t.Fatal("accepted invalid bytes")
	}
}

// A first frame that covers part of a GIF's canvas is refused rather than
// scaled onto a canvas whose background it does not carry.
func TestFitImageRefusesAPartialGIFFrame(t *testing.T) {
	frame := image.NewPaletted(image.Rect(100, 50, 200, 70), color.Palette{color.Black, color.White})
	var buf bytes.Buffer
	if err := gif.EncodeAll(&buf, &gif.GIF{Image: []*image.Paletted{frame}, Delay: []int{0}, Config: image.Config{ColorModel: frame.Palette, Width: 2400, Height: 900}}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := FitImage(buf.Bytes(), "image/gif"); err == nil {
		t.Fatal("a partial GIF frame was scaled")
	}
}
