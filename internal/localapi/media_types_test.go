package localapi

import "testing"

func TestSafeMediaTypeNormalisesCaseAndParameters(t *testing.T) {
	for in, want := range map[string]string{
		"Image/PNG; charset=x": "image/png",
		"video/MP4":            "video/mp4",
		"image/SVG+xml":        "text/plain; charset=utf-8",
		"Text/HTML; a=b":       "text/plain; charset=utf-8",
		"IMAGE/svg+XML":        "text/plain; charset=utf-8",
		"image/heic":           "",
		"application/PDF":      "",
	} {
		got, ok := SafeMediaType(in)
		if got != want || ok != (want != "") {
			t.Errorf("SafeMediaType(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
}
