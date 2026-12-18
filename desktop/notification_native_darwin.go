package main

/*
#cgo LDFLAGS: -framework AppKit -framework UserNotifications
#include <stdlib.h>

void steadInstallNotifications(void);
void steadInvalidateNotifications(void);
const char *steadNotificationPermission(int request);
void steadPostNotification(const char *token, const char *title, const char *body, int reading);
*/
import "C"

import "unsafe"

var (
	notificationClick   func(string)
	notificationFailure func()
)

// installNotifications makes Stead the delegate of the macOS notification
// center. Call it before wails.Run, on the main goroutine, so a click that
// launches Stead still reaches the delegate. It asks for no permission. Without
// an app bundle notifications are unavailable and every post fails.
func installNotifications(click func(token string), failure func()) {
	notificationClick, notificationFailure = click, failure
	C.steadInstallNotifications()
}

// notificationPermission reports "off" (never asked), "denied", "authorized"
// or "unavailable". Only request=true can show the system prompt. It blocks
// until macOS answers, so never call it on the main thread.
func notificationPermission(request bool) string {
	r := C.int(0)
	if request {
		r = 1
	}
	return C.GoString(C.steadNotificationPermission(r))
}

func invalidatePendingNotifications() { C.steadInvalidateNotifications() }

// postNotification shows a banner whose request identifier is token, also
// while Stead is in front. With reading set it is dropped when the owner is
// looking at the Stead window (active app, main window key, visible, not
// minimized). It returns at once; a failure to post arrives through failure.
func postNotification(token, title, body string, reading bool) {
	cToken, cTitle, cBody := C.CString(token), C.CString(title), C.CString(body)
	defer C.free(unsafe.Pointer(cToken))
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cBody))
	r := C.int(0)
	if reading {
		r = 1
	}
	C.steadPostNotification(cToken, cTitle, cBody, r)
}

//export steadNotificationClicked
func steadNotificationClicked(token *C.char) {
	go notificationClick(C.GoString(token))
}

//export steadNotificationFailed
func steadNotificationFailed() {
	go notificationFailure()
}
