package main

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/nickspopov/stead/internal/localapi"
)

// fakeNative replaces the confirm dialog and the browser for one test.
func fakeNative(t *testing.T, answer bool) (asked, opened *[]string) {
	asked, opened = &[]string{}, &[]string{}
	prevConfirm, prevOpen := confirmOpen, openBrowser
	confirmOpen = func(_ context.Context, target string) (bool, error) {
		*asked = append(*asked, target)
		return answer, nil
	}
	openBrowser = func(_ context.Context, target string) { *opened = append(*opened, target) }
	t.Cleanup(func() { confirmOpen, openBrowser = prevConfirm, prevOpen })
	return asked, opened
}

func TestOpenURLRejectsNonWebSchemes(t *testing.T) {
	asked, opened := fakeNative(t, true)
	app := newApp("", filepath.Join(t.TempDir(), "missing"))
	for _, raw := range []string{"javascript:alert(1)", "JavaScript:alert(1)", "file:///etc/passwd", "data:text/html,<script>x</script>", "ftp://example.com/", "http:example.com", "/home/x/file.txt", ""} {
		ok, err := app.OpenURL(raw)
		var body localapi.Error
		if ok || err == nil || json.Unmarshal([]byte(err.Error()), &body) != nil || body.Code != localapi.CodeInvalidRequest {
			t.Fatalf("OpenURL(%q) = %v, %v", raw, ok, err)
		}
	}
	if len(*asked) != 0 || len(*opened) != 0 {
		t.Fatalf("rejected links reached a dialog %v or the browser %v", *asked, *opened)
	}
}

func TestOpenURLOpensLoopbackWithoutConfirmation(t *testing.T) {
	asked, opened := fakeNative(t, false)
	app := newApp("", filepath.Join(t.TempDir(), "missing"))
	links := []string{"http://localhost:8080/x", "https://127.0.0.1/", "http://[::1]:3000/"}
	for _, raw := range links {
		if ok, err := app.OpenURL(raw); !ok || err != nil {
			t.Fatalf("OpenURL(%q) = %v, %v", raw, ok, err)
		}
	}
	if len(*asked) != 0 || len(*opened) != len(links) {
		t.Fatalf("asked %v, opened %v", *asked, *opened)
	}
}

func TestOpenURLAsksBeforeOpeningAnotherHost(t *testing.T) {
	app := newApp("", filepath.Join(t.TempDir(), "missing"))
	for _, raw := range []string{"https://example.com/a?b=c", "http://localhost@evil.example/"} {
		asked, opened := fakeNative(t, false)
		if ok, err := app.OpenURL(raw); ok || err != nil || len(*asked) != 1 || len(*opened) != 0 {
			t.Fatalf("declined %q: ok=%v err=%v asked=%v opened=%v", raw, ok, err, *asked, *opened)
		}
		asked, opened = fakeNative(t, true)
		if ok, err := app.OpenURL(raw); !ok || err != nil || len(*asked) != 1 || len(*opened) != 1 || (*opened)[0] != raw {
			t.Fatalf("confirmed %q: ok=%v err=%v asked=%v opened=%v", raw, ok, err, *asked, *opened)
		}
	}
}
