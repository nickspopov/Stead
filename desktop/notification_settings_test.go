package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNotificationPreferenceMigration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home")
	for _, c := range []struct {
		saved             string
		enabled, previews bool
	}{
		{"", false, true},
		{"on", true, false},
		{`{"enabled":true,"previews":true}`, true, true},
		{`{"enabled":false,"previews":false}`, false, false},
		{"on\n", false, false},
	} {
		if c.saved != "" {
			if err := os.WriteFile(path+".notifications", []byte(c.saved), 0600); err != nil {
				t.Fatal(err)
			}
		}
		if n := newApp("", path).notices; n.enabled != c.enabled || n.previews != c.previews {
			t.Fatal(c.saved, n.enabled, n.previews)
		}
	}
}

func TestNotificationPreviewChoice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home")
	a := newApp("", path)
	requests := 0
	a.notices.permission = func(request bool) string {
		if request {
			requests++
		}
		return "authorized"
	}
	if got, err := a.SetNotificationPreviews(false); err != nil || got.Enabled || got.Previews || requests != 0 {
		t.Fatal(got, err, requests)
	}
	for _, enable := range []bool{true, false, true} {
		if got, err := a.SetNotifications(enable); err != nil || got.Enabled != enable || got.Previews {
			t.Fatal(got, err)
		}
	}
	data, _ := os.ReadFile(path + ".notifications")
	if string(data) == "on" || newApp("", path).notices.previews {
		t.Fatal("previews opt-out lost or readable as legacy on:", string(data))
	}
	if got, err := a.SetNotificationPreviews(true); err != nil || !got.Enabled || !got.Previews || !newApp("", path).notices.previews || requests != 2 {
		t.Fatal(got, err, requests)
	}
}

func TestPreviewChangeCancelsPendingPermission(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home")
	a := newApp("", path)
	prompt, allow, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	a.notices.permission = func(request bool) string {
		if request {
			close(prompt)
			<-allow
		}
		return "authorized"
	}
	go func() {
		defer close(done)
		if got, err := a.SetNotifications(true); err != nil || got.Enabled {
			t.Error(got, err)
		}
	}()
	<-prompt
	if _, err := a.SetNotificationPreviews(false); err != nil {
		t.Fatal(err)
	}
	close(allow)
	<-done
	if n := newApp("", path).notices; a.notices.enabled || n.enabled || n.previews {
		t.Fatal("late permission enabled notifications")
	}
}

func TestUnsavedOptOutHolds(t *testing.T) {
	a := newApp("", filepath.Join(t.TempDir(), "home"))
	a.notices.permission = func(bool) string { return "authorized" }
	if _, err := a.SetNotifications(true); err != nil {
		t.Fatal(err)
	}
	a.notices.path += "/unwritable"
	if _, err := a.SetNotificationPreviews(false); err == nil || a.notices.previews {
		t.Fatal("preview opt-out not applied")
	}
	if _, err := a.SetNotifications(false); err == nil || a.notices.enabled {
		t.Fatal("opt-out not applied")
	}
}
