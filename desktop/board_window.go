package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const (
	boardWindowScheme = "stead-board"
	boardWindowHost   = "board"
	// maxBoardRPCBytes bounds one WKScriptMessage JSON payload from a board window.
	maxBoardRPCBytes = 8 << 20
	// maxBoardMediaBodyBytes lets the daemon enforce MaxNewPictureBytes (20 MiB)
	// and return its structured TooLarge error rather than truncating silently.
	maxBoardMediaBodyBytes = (20 << 20) + 1
)

var boardSlugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

// BoardWindowPrefs carries the visual preferences a standalone board window
// cannot read from the main window's localStorage (different origin).
type BoardWindowPrefs struct {
	Appearance string `json:"appearance,omitempty"`
	TextSize   int    `json:"textSize,omitempty"`
}

func normalizeBoardPrefs(p BoardWindowPrefs) BoardWindowPrefs {
	switch p.Appearance {
	case "light", "dark", "system":
	default:
		p.Appearance = "system"
	}
	if p.TextSize == 0 {
		p.TextSize = 14
	} else if p.TextSize < 12 {
		p.TextSize = 12
	} else if p.TextSize > 18 {
		p.TextSize = 18
	}
	return p
}

func isGlobalBoardScope(scope string) bool {
	if scope == "global" {
		return true
	}
	return strings.HasPrefix(scope, "global:") && boardSlugPattern.MatchString(scope[len("global:"):])
}

type boardWindowKey struct {
	profile string
	scope   string
}

type boardWindow struct {
	id      uint64
	profile string
	scope   string
}

type boardWindowDriver interface {
	supported() bool
	open(id uint64, targetURL, title, prefsJSON string) error
	focus(id uint64)
	evalJS(id uint64, script string)
	close(id uint64)
}

type boardWindowManager struct {
	mu         sync.Mutex
	driver     boardWindowDriver
	nextID     uint64
	byID       map[uint64]*boardWindow
	byKey      map[boardWindowKey]uint64
	prefs      BoardWindowPrefs
	distFS     fs.FS
	fileServer http.Handler
}

func newBoardWindowManager(driver boardWindowDriver) *boardWindowManager {
	sub, _ := fs.Sub(assets, "frontend/dist")
	var fileServer http.Handler
	if sub != nil {
		fileServer = allowModuleScripts(http.FileServer(http.FS(sub)))
	}
	return &boardWindowManager{
		driver:     driver,
		byID:       make(map[uint64]*boardWindow),
		byKey:      make(map[boardWindowKey]uint64),
		prefs:      normalizeBoardPrefs(BoardWindowPrefs{}),
		distFS:     sub,
		fileServer: fileServer,
	}
}

func (m *boardWindowManager) supported() bool {
	return m != nil && m.driver != nil && m.driver.supported()
}

func (m *boardWindowManager) open(profile, scope string, prefs BoardWindowPrefs) error {
	if !m.supported() {
		return pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "separate board windows are not supported on this platform"})
	}
	profile = strings.TrimSpace(profile)
	scope = strings.TrimSpace(scope)
	if !profilePattern.MatchString(profile) {
		return pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "invalid agent profile"})
	}
	if !isGlobalBoardScope(scope) {
		return pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "only global boards can open in a separate window"})
	}
	norm := normalizeBoardPrefs(prefs)
	prefsRaw, _ := json.Marshal(norm)

	key := boardWindowKey{profile: profile, scope: scope}
	m.mu.Lock()
	m.prefs = norm
	if existingID, ok := m.byKey[key]; ok {
		m.mu.Unlock()
		m.driver.evalJS(existingID, "window.__steadBoardPrefs&&window.__steadBoardPrefs("+string(prefsRaw)+");")
		m.driver.focus(existingID)
		return nil
	}
	m.nextID++
	id := m.nextID
	m.byID[id] = &boardWindow{id: id, profile: profile, scope: scope}
	m.byKey[key] = id
	m.mu.Unlock()

	q := url.Values{}
	q.Set("board", scope)
	q.Set("profile", profile)
	targetURL := fmt.Sprintf("%s://%s/board-window.html?%s", boardWindowScheme, boardWindowHost, q.Encode())
	if err := m.driver.open(id, targetURL, "Board", string(prefsRaw)); err != nil {
		m.onClosed(id)
		return err
	}
	return nil
}

func (m *boardWindowManager) setPrefs(prefs BoardWindowPrefs) {
	if m == nil || m.driver == nil {
		return
	}
	norm := normalizeBoardPrefs(prefs)
	raw, _ := json.Marshal(norm)
	script := "window.__steadBoardPrefs&&window.__steadBoardPrefs(" + string(raw) + ");"
	m.mu.Lock()
	m.prefs = norm
	ids := make([]uint64, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.driver.evalJS(id, script)
	}
}

func (m *boardWindowManager) onClosed(id uint64) {
	m.mu.Lock()
	if w, ok := m.byID[id]; ok {
		delete(m.byID, id)
		key := boardWindowKey{profile: w.profile, scope: w.scope}
		if m.byKey[key] == id {
			delete(m.byKey, key)
		}
	}
	m.mu.Unlock()
}

func (m *boardWindowManager) closeAll() {
	if m == nil || m.driver == nil {
		return
	}
	m.mu.Lock()
	ids := make([]uint64, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	clear(m.byID)
	clear(m.byKey)
	m.mu.Unlock()
	for _, id := range ids {
		m.driver.close(id)
	}
}

func (m *boardWindowManager) broadcast(u Update) {
	if m == nil || m.driver == nil {
		return
	}
	isConn := u.State != ""
	isResync := u.Event != nil && u.Event.Kind == localapi.EventResync
	isBoardChanged := u.Event != nil && u.Event.Kind == localapi.EventBoardChanged && u.Event.ProfileID != ""
	if !isConn && !isResync && !isBoardChanged {
		return
	}
	var changedScope string
	if isBoardChanged && len(u.Event.Payload) > 0 {
		var p struct {
			Scope string `json:"scope"`
		}
		_ = json.Unmarshal(u.Event.Payload, &p)
		changedScope = p.Scope
	}
	m.mu.Lock()
	var targets []uint64
	for id, w := range m.byID {
		if isConn || isResync || (w.profile == u.Event.ProfileID && (changedScope == "" || changedScope == w.scope)) {
			targets = append(targets, id)
		}
	}
	m.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return
	}
	script := "window.__steadBoardEvent&&window.__steadBoardEvent(" + string(raw) + ");"
	for _, id := range targets {
		m.evalIfOpen(id, script)
	}
}

func (m *boardWindowManager) evalIfOpen(id uint64, script string) {
	m.mu.Lock()
	_, ok := m.byID[id]
	m.mu.Unlock()
	if !ok {
		return
	}
	m.driver.evalJS(id, script)
}

func (m *boardWindowManager) lookup(id uint64) (boardWindow, bool) {
	m.mu.Lock()
	w, ok := m.byID[id]
	m.mu.Unlock()
	if !ok {
		return boardWindow{}, false
	}
	return *w, true
}

type boardRPCRequest struct {
	ID     int64             `json:"id"`
	Method string            `json:"method"`
	Args   []json.RawMessage `json:"args"`
}

func (m *boardWindowManager) handleRPC(a *App, winID uint64, raw string) {
	win, ok := m.lookup(winID)
	if !ok {
		return
	}
	if len(raw) > maxBoardRPCBytes {
		return
	}
	var req boardRPCRequest
	if err := json.Unmarshal([]byte(raw), &req); err != nil || req.ID <= 0 || req.Method == "" {
		return
	}
	res, err := m.dispatchRPC(a, win, req.Method, req.Args)
	m.sendRPCReply(winID, req.ID, res, err)
}

func (m *boardWindowManager) sendRPCReply(winID uint64, reqID int64, res any, err error) {
	if err != nil {
		msg, _ := json.Marshal(err.Error())
		m.evalIfOpen(winID, fmt.Sprintf("window.__steadBoardReply&&window.__steadBoardReply(%d,false,%s);", reqID, msg))
		return
	}
	payload, merr := json.Marshal(res)
	if merr != nil {
		msg, _ := json.Marshal(merr.Error())
		m.evalIfOpen(winID, fmt.Sprintf("window.__steadBoardReply&&window.__steadBoardReply(%d,false,%s);", reqID, msg))
		return
	}
	m.evalIfOpen(winID, fmt.Sprintf("window.__steadBoardReply&&window.__steadBoardReply(%d,true,%s);", reqID, payload))
}

func decodeArg[T any](args []json.RawMessage, idx int) (T, error) {
	var zero T
	if idx >= len(args) {
		return zero, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "missing argument"})
	}
	dec := json.NewDecoder(bytes.NewReader(args[idx]))
	if err := dec.Decode(&zero); err != nil {
		return zero, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "invalid argument type"})
	}
	return zero, nil
}

func checkBoardScope(win boardWindow, profile, scope string) error {
	if profile != win.profile || scope != win.scope {
		return pageError(&localclient.Error{Code: localapi.CodeForbidden, Message: "board window may access only its own board"})
	}
	return nil
}

func isJSONObject(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) >= 2 && trimmed[0] == '{' && trimmed[len(trimmed)-1] == '}' && json.Valid(trimmed)
}

func (m *boardWindowManager) dispatchRPC(a *App, win boardWindow, method string, args []json.RawMessage) (any, error) {
	switch method {
	case "Home":
		if len(args) != 0 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "Home takes no arguments"})
		}
		return a.Home(), nil

	case "Profiles":
		if len(args) != 0 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "Profiles takes no arguments"})
		}
		reply, err := a.Profiles()
		if err != nil {
			return nil, err
		}
		// Expose only this window's own profile so it cannot enumerate other agents.
		filtered := make([]localapi.Profile, 0, 1)
		for _, p := range reply.Data.Profiles {
			if p.ID == win.profile {
				filtered = append(filtered, p)
				break
			}
		}
		reply.Data.Profiles = filtered
		return reply, nil

	case "Board":
		if len(args) != 2 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "Board takes 2 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		return a.Board(profile, scope)

	case "BoardData":
		if len(args) != 4 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "BoardData takes 4 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		revision, err := decodeArg[int64](args, 2)
		if err != nil {
			return nil, err
		}
		force, err := decodeArg[bool](args, 3)
		if err != nil {
			return nil, err
		}
		return a.BoardData(profile, scope, revision, force)

	case "SetBoardState":
		if len(args) != 4 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "SetBoardState takes 4 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		revision, err := decodeArg[int64](args, 2)
		if err != nil {
			return nil, err
		}
		if !isJSONObject(args[3]) {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "board state must be a JSON object"})
		}
		return a.SetBoardState(profile, scope, revision, args[3])

	case "BoardAction":
		if len(args) != 6 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "BoardAction takes 6 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		requestID, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, err
		}
		revision, err := decodeArg[int64](args, 3)
		if err != nil {
			return nil, err
		}
		label, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, err
		}
		if !json.Valid(args[5]) {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "invalid action payload"})
		}
		return a.BoardAction(profile, scope, requestID, revision, label, args[5])

	case "BoardFiles":
		if len(args) != 6 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "BoardFiles takes 6 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		revision, err := decodeArg[int64](args, 2)
		if err != nil {
			return nil, err
		}
		grant, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, err
		}
		op, err := decodeArg[string](args, 4)
		if err != nil {
			return nil, err
		}
		if !isJSONObject(args[5]) {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "board files args must be a JSON object"})
		}
		return a.BoardFiles(profile, scope, revision, grant, op, args[5])

	case "AnswerBoardAccess":
		if len(args) != 4 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "AnswerBoardAccess takes 4 arguments"})
		}
		profile, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		scope, err := decodeArg[string](args, 1)
		if err != nil {
			return nil, err
		}
		if err := checkBoardScope(win, profile, scope); err != nil {
			return nil, err
		}
		id, err := decodeArg[string](args, 2)
		if err != nil {
			return nil, err
		}
		action, err := decodeArg[string](args, 3)
		if err != nil {
			return nil, err
		}
		return a.AnswerBoardAccess(profile, scope, id, action)

	case "OpenBoardURL":
		if len(args) != 1 {
			return nil, pageError(&localclient.Error{Code: localapi.CodeInvalidRequest, Message: "OpenBoardURL takes 1 argument"})
		}
		rawURL, err := decodeArg[string](args, 0)
		if err != nil {
			return nil, err
		}
		return a.OpenBoardURL(rawURL)

	default:
		return nil, pageError(&localclient.Error{Code: localapi.CodeForbidden, Message: "method not allowed in board window"})
	}
}

// serveRequest handles stead-board://board/* requests from one board window:
// built assets (GET only) and that window's own board media routes (GET/POST).
func (m *boardWindowManager) serveRequest(a *App, winID uint64, method, rawURL string, body []byte) (int, map[string]string, []byte) {
	win, ok := m.lookup(winID)
	if !ok {
		return http.StatusNotFound, map[string]string{"Content-Type": "text/plain"}, []byte("window closed")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != boardWindowScheme || u.Host != boardWindowHost {
		return http.StatusForbidden, map[string]string{"Content-Type": "text/plain"}, []byte("forbidden")
	}
	escaped := u.EscapedPath()
	if strings.HasPrefix(escaped, "/media/") {
		if method != http.MethodGet && method != http.MethodPost {
			return http.StatusMethodNotAllowed, map[string]string{"Content-Type": "text/plain"}, []byte("method not allowed")
		}
		if !isOwnBoardMediaPath(escaped, win) {
			return http.StatusForbidden, map[string]string{"Content-Type": "text/plain"}, []byte("forbidden")
		}
		req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
		if err != nil {
			return http.StatusBadRequest, map[string]string{"Content-Type": "text/plain"}, []byte("bad request")
		}
		rec := httptest.NewRecorder()
		mediaHandler{a}.ServeHTTP(rec, req)
		return recordResponse(rec)
	}
	if method != http.MethodGet {
		return http.StatusMethodNotAllowed, map[string]string{"Content-Type": "text/plain"}, []byte("method not allowed")
	}
	if m.fileServer == nil || strings.Contains(escaped, "..") {
		return http.StatusNotFound, map[string]string{"Content-Type": "text/plain"}, []byte("not found")
	}
	clean := strings.TrimPrefix(path.Clean("/"+u.Path), "/")
	if clean == "" {
		return http.StatusNotFound, map[string]string{"Content-Type": "text/plain"}, []byte("not found")
	}
	if _, err := fs.Stat(m.distFS, clean); err != nil {
		return http.StatusNotFound, map[string]string{"Content-Type": "text/plain"}, []byte("not found")
	}
	req, err := http.NewRequest(http.MethodGet, "/"+clean, nil)
	if err != nil {
		return http.StatusBadRequest, map[string]string{"Content-Type": "text/plain"}, []byte("bad request")
	}
	rec := httptest.NewRecorder()
	rec.Header().Set("X-Content-Type-Options", "nosniff")
	m.fileServer.ServeHTTP(rec, req)
	return recordResponse(rec)
}

func isOwnBoardMediaPath(escapedPath string, win boardWindow) bool {
	parts := strings.Split(escapedPath, "/")
	if len(parts) != 7 || parts[0] != "" || parts[1] != "media" || parts[4] != "boards" || parts[6] != "media" {
		return false
	}
	if !numberPattern.MatchString(parts[2]) || parts[3] != win.profile || !scopePattern.MatchString(parts[5]) {
		return false
	}
	scope, err := url.PathUnescape(parts[5])
	return err == nil && scope == win.scope
}

func recordResponse(rec *httptest.ResponseRecorder) (int, map[string]string, []byte) {
	headers := make(map[string]string, len(rec.Header()))
	for k, vals := range rec.Header() {
		if len(vals) > 0 {
			headers[k] = strings.Join(vals, ", ")
		}
	}
	return rec.Code, headers, rec.Body.Bytes()
}

// OpenBoardWindow opens one global board in its own native window (macOS only),
// or focuses the existing window for that profile and scope.
func (a *App) OpenBoardWindow(profile, scope string, prefs BoardWindowPrefs) error {
	if a.boardWindows == nil {
		return errors.New("board windows unavailable")
	}
	return a.boardWindows.open(profile, scope, prefs)
}

// SetBoardWindowPrefs updates visual preferences (theme, text size) on open
// standalone board windows.
func (a *App) SetBoardWindowPrefs(prefs BoardWindowPrefs) {
	if a.boardWindows != nil {
		a.boardWindows.setPrefs(prefs)
	}
}
