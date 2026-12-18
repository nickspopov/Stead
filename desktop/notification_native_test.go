package main

import (
	"testing"
	"time"
)

// A test binary has no app bundle, so notifications must stay unavailable
// without touching the notification center.
func TestNotificationsUnavailableWithoutBundle(t *testing.T) {
	failed := make(chan struct{}, 1)
	installNotifications(func(string) { t.Error("unexpected click") }, func() { failed <- struct{}{} })
	for _, request := range []bool{false, true} {
		if got := notificationPermission(request); got != "unavailable" {
			t.Fatalf("notificationPermission(%v) = %q, want unavailable", request, got)
		}
	}
	postNotification("token", "Title", "Body", false)
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Fatal("post without a bundle did not report failure")
	}
}
