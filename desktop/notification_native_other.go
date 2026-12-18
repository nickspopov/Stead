//go:build !darwin

package main

var notificationFailure func()

// Native notifications exist only on macOS; elsewhere they are unavailable and
// every post fails.
func installNotifications(click func(token string), failure func()) {
	notificationFailure = failure
}

func notificationPermission(request bool) string { return "unavailable" }

func invalidatePendingNotifications() {}

func postNotification(token, title, body string, reading bool) {
	go notificationFailure()
}
