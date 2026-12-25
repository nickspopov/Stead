//go:build darwin

package main

/*
#cgo LDFLAGS: -framework AppKit -framework WebKit
#include <stdint.h>
#include <stdlib.h>

void steadBoardWindowOpen(uint64_t winID, const char *url, const char *title, const char *prefsJSON);
void steadBoardWindowFocus(uint64_t winID);
void steadBoardWindowSetPrefs(uint64_t winID, const char *prefsJSON);
void steadBoardWindowSetAlwaysOnTop(uint64_t winID, int on);
void steadBoardWindowEvalJS(uint64_t winID, const char *script);
void steadBoardWindowClose(uint64_t winID);
void steadBoardWindowSchemeRespond(uint64_t winID, uint64_t taskID, int status, const char *headersJSON, const void *body, int bodyLen);
*/
import "C"

import (
	"encoding/json"
	"sync"
	"unsafe"
)

var (
	boardWindowAppMu sync.RWMutex
	boardWindowApp   *App
)

func newDefaultBoardWindowDriver(a *App) boardWindowDriver {
	boardWindowAppMu.Lock()
	boardWindowApp = a
	boardWindowAppMu.Unlock()
	return darwinBoardWindowDriver{}
}

type darwinBoardWindowDriver struct{}

func (darwinBoardWindowDriver) supported() bool { return true }

func (darwinBoardWindowDriver) open(id uint64, targetURL, title, prefsJSON string) error {
	cURL := C.CString(targetURL)
	cTitle := C.CString(title)
	cPrefs := C.CString(prefsJSON)
	defer C.free(unsafe.Pointer(cURL))
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cPrefs))
	C.steadBoardWindowOpen(C.uint64_t(id), cURL, cTitle, cPrefs)
	return nil
}

func (darwinBoardWindowDriver) focus(id uint64) {
	C.steadBoardWindowFocus(C.uint64_t(id))
}

func (darwinBoardWindowDriver) setPrefs(id uint64, prefsJSON string) {
	cPrefs := C.CString(prefsJSON)
	defer C.free(unsafe.Pointer(cPrefs))
	C.steadBoardWindowSetPrefs(C.uint64_t(id), cPrefs)
}

func (darwinBoardWindowDriver) setAlwaysOnTop(id uint64, on bool) {
	v := C.int(0)
	if on {
		v = 1
	}
	C.steadBoardWindowSetAlwaysOnTop(C.uint64_t(id), v)
}

func (darwinBoardWindowDriver) evalJS(id uint64, script string) {
	cScript := C.CString(script)
	defer C.free(unsafe.Pointer(cScript))
	C.steadBoardWindowEvalJS(C.uint64_t(id), cScript)
}

func (darwinBoardWindowDriver) close(id uint64) {
	C.steadBoardWindowClose(C.uint64_t(id))
}

func currentBoardWindowApp() *App {
	boardWindowAppMu.RLock()
	a := boardWindowApp
	boardWindowAppMu.RUnlock()
	return a
}

//export steadBoardWindowRPC
func steadBoardWindowRPC(winID C.uint64_t, payload *C.char) {
	raw := C.GoString(payload)
	a := currentBoardWindowApp()
	if a == nil || a.boardWindows == nil {
		return
	}
	go a.boardWindows.acceptRPC(a, uint64(winID), raw)()
}

//export steadBoardWindowSchemeRequest
func steadBoardWindowSchemeRequest(winID C.uint64_t, taskID C.uint64_t, method *C.char, rawURL *C.char, body unsafe.Pointer, bodyLen C.int) {
	m := C.GoString(method)
	u := C.GoString(rawURL)
	var data []byte
	if body != nil && bodyLen > 0 {
		data = C.GoBytes(body, bodyLen)
	}
	wid := uint64(winID)
	tid := uint64(taskID)
	go func() {
		a := currentBoardWindowApp()
		status := 404
		headers := map[string]string{"Content-Type": "text/plain"}
		respBody := []byte("unavailable")
		if a != nil && a.boardWindows != nil {
			status, headers, respBody = a.boardWindows.serveRequest(a, wid, m, u, data)
		}
		hJSON, _ := json.Marshal(headers)
		cHeaders := C.CString(string(hJSON))
		defer C.free(unsafe.Pointer(cHeaders))
		var ptr unsafe.Pointer
		if len(respBody) > 0 {
			ptr = unsafe.Pointer(&respBody[0])
		}
		C.steadBoardWindowSchemeRespond(C.uint64_t(wid), C.uint64_t(tid), C.int(status), cHeaders, ptr, C.int(len(respBody)))
	}()
}

//export steadBoardWindowClosed
func steadBoardWindowClosed(winID C.uint64_t) {
	id := uint64(winID)
	go func() {
		a := currentBoardWindowApp()
		if a == nil || a.boardWindows == nil {
			return
		}
		a.boardWindows.onClosed(id)
	}()
}
