package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

const (
	boardWindowScheme = "stead-board"
	boardWindowHost   = "board"
	maxBoardRPCBytes  = 8 << 20
)

var (
	boardSlugPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	rpcIDPrefix        = regexp.MustCompile(`"id"\s*:\s*([1-9][0-9]{0,17})`)
	boardScopedMethods = map[string]bool{
		"Board": true, "BoardData": true, "SetBoardState": true,
		"BoardAction": true, "BoardFiles": true, "AnswerBoardAccess": true,
	}
)

// BoardWindowPrefs carries visual preferences a board window cannot read from
// the main window's localStorage (different origin).
type BoardWindowPrefs struct {
	Appearance string `json:"appearance,omitempty"`
	TextSize   int    `json:"textSize,omitempty"`
}

func normalizeBoardPrefs(p BoardWindowPrefs) BoardWindowPrefs {
	if p.Appearance != "light" && p.Appearance != "dark" && p.Appearance != "system" {
		p.Appearance = "system"
	}
	if p.TextSize == 0 {
		p.TextSize = 14
	}
	p.TextSize = max(12, min(18, p.TextSize))
	return p
}

func rpcErr(code, msg string) error {
	return pageError(&localclient.Error{Code: code, Message: msg})
}

type (
	boardWindowKey struct{ profile, scope string }
	boardWindow    struct {
		id, generation uint64
		profile, scope string
	}
	boardWindowDriver interface {
		supported() bool
		open(id uint64, targetURL, title, prefsJSON string) error
		focus(id uint64)
		evalJS(id uint64, script string)
		close(id uint64)
	}
	boardWindowManager struct {
		mu         sync.Mutex
		driver     boardWindowDriver
		generation uint64
		nextID     uint64
		byID       map[uint64]*boardWindow
		byKey      map[boardWindowKey]uint64
		distFS     fs.FS
		fileServer http.Handler
	}
)

func newBoardWindowManager(driver boardWindowDriver) *boardWindowManager {
	sub, _ := fs.Sub(assets, "frontend/dist")
	var fsrv http.Handler
	if sub != nil {
		fsrv = allowModuleScripts(http.FileServer(http.FS(sub)))
	}
	return &boardWindowManager{
		driver: driver, byID: make(map[uint64]*boardWindow), byKey: make(map[boardWindowKey]uint64),
		distFS: sub, fileServer: fsrv,
	}
}

func (m *boardWindowManager) supported() bool {
	return m != nil && m.driver != nil && m.driver.supported()
}

// setGeneration advances the active generation and drains older windows; callers close them outside App.mu.
func (m *boardWindowManager) setGeneration(gen uint64) []uint64 {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if gen > 0 {
		m.generation = gen
	}
	ids := make([]uint64, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	clear(m.byID)
	clear(m.byKey)
	m.mu.Unlock()
	return ids
}

func (m *boardWindowManager) closeIDs(ids []uint64) {
	if m == nil || m.driver == nil {
		return
	}
	for _, id := range ids {
		m.driver.close(id)
	}
}

func (m *boardWindowManager) closeAll() { m.closeIDs(m.setGeneration(0)) }

func (m *boardWindowManager) open(gen uint64, profile, scope string, prefs BoardWindowPrefs) error {
	if !m.supported() {
		return rpcErr(localapi.CodeInvalidRequest, "separate board windows are not supported on this platform")
	}
	profile, scope = strings.TrimSpace(profile), strings.TrimSpace(scope)
	if !profilePattern.MatchString(profile) {
		return rpcErr(localapi.CodeInvalidRequest, "invalid agent profile")
	}
	if scope != "global" && (!strings.HasPrefix(scope, "global:") || !boardSlugPattern.MatchString(scope[len("global:"):])) {
		return rpcErr(localapi.CodeInvalidRequest, "only global boards can open in a separate window")
	}
	prefsRaw, _ := json.Marshal(normalizeBoardPrefs(prefs))
	key := boardWindowKey{profile, scope}
	m.mu.Lock()
	if gen != m.generation {
		m.mu.Unlock()
		return rpcErr(codeStaleGeneration, "home changed while opening board window")
	}
	if existingID, ok := m.byKey[key]; ok {
		m.mu.Unlock()
		m.driver.evalJS(existingID, "window.__steadBoardPrefs&&window.__steadBoardPrefs("+string(prefsRaw)+");")
		m.driver.focus(existingID)
		return nil
	}
	m.nextID++
	id := m.nextID
	m.byID[id] = &boardWindow{id: id, generation: gen, profile: profile, scope: scope}
	m.byKey[key] = id
	m.mu.Unlock()

	q := url.Values{"board": {scope}, "profile": {profile}}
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
	raw, _ := json.Marshal(normalizeBoardPrefs(prefs))
	m.mu.Lock()
	ids := make([]uint64, 0, len(m.byID))
	for id := range m.byID {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	m.deliver(ids, "window.__steadBoardPrefs&&window.__steadBoardPrefs("+string(raw)+");")
}

func (m *boardWindowManager) onClosed(id uint64) {
	m.mu.Lock()
	if w, ok := m.byID[id]; ok {
		delete(m.byID, id)
		if key := (boardWindowKey{w.profile, w.scope}); m.byKey[key] == id {
			delete(m.byKey, key)
		}
	}
	m.mu.Unlock()
}

// prepareBroadcast collects target windows of u's generation without calling AppKit.
func (m *boardWindowManager) prepareBroadcast(u Update) ([]uint64, string) {
	if m == nil || m.driver == nil {
		return nil, ""
	}
	isConn := u.State != ""
	isResync := u.Event != nil && u.Event.Kind == localapi.EventResync
	isBoard := u.Event != nil && u.Event.Kind == localapi.EventBoardChanged && u.Event.ProfileID != ""
	if !isConn && !isResync && !isBoard {
		return nil, ""
	}
	var p struct {
		Scope string `json:"scope"`
	}
	if isBoard && len(u.Event.Payload) > 0 {
		_ = json.Unmarshal(u.Event.Payload, &p)
	}
	m.mu.Lock()
	var targets []uint64
	for id, w := range m.byID {
		if w.generation == u.Generation && (isConn || isResync || (w.profile == u.Event.ProfileID && (p.Scope == "" || p.Scope == w.scope))) {
			targets = append(targets, id)
		}
	}
	m.mu.Unlock()
	if len(targets) == 0 {
		return nil, ""
	}
	raw, err := json.Marshal(u)
	if err != nil {
		return nil, ""
	}
	return targets, "window.__steadBoardEvent&&window.__steadBoardEvent(" + string(raw) + ");"
}

func (m *boardWindowManager) deliver(ids []uint64, script string) {
	if m == nil || m.driver == nil || script == "" {
		return
	}
	for _, id := range ids {
		if _, ok := m.lookup(id); ok {
			m.driver.evalJS(id, script)
		}
	}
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

func extractRPCID(raw string) int64 {
	if len(raw) > 128 {
		raw = raw[:128]
	}
	if match := rpcIDPrefix.FindStringSubmatch(raw); len(match) == 2 {
		if id, err := strconv.ParseInt(match[1], 10, 64); err == nil && id > 0 {
			return id
		}
	}
	return 0
}

func (m *boardWindowManager) handleRPC(a *App, winID uint64, raw string) {
	win, ok := m.lookup(winID)
	if !ok {
		return
	}
	if len(raw) > maxBoardRPCBytes {
		if id := extractRPCID(raw); id > 0 {
			m.sendRPCReply(winID, id, nil, rpcErr(localapi.CodeInvalidRequest, "request too large"))
		}
		return
	}
	var req struct {
		ID     int64             `json:"id"`
		Method string            `json:"method"`
		Args   []json.RawMessage `json:"args"`
	}
	if err := json.Unmarshal([]byte(raw), &req); err != nil || req.ID <= 0 || req.Method == "" {
		if id := max(req.ID, extractRPCID(raw)); id > 0 {
			m.sendRPCReply(winID, id, nil, rpcErr(localapi.CodeInvalidRequest, "malformed board request"))
		}
		return
	}
	res, err := m.dispatchRPC(a, win, req.Method, req.Args)
	m.sendRPCReply(winID, req.ID, res, err)
}

func (m *boardWindowManager) sendRPCReply(winID uint64, reqID int64, res any, err error) {
	okFlag := "true"
	var payload []byte
	if err == nil {
		payload, err = json.Marshal(res)
	}
	if err != nil {
		okFlag = "false"
		payload, _ = json.Marshal(err.Error())
	}
	m.deliver([]uint64{winID}, fmt.Sprintf("window.__steadBoardReply&&window.__steadBoardReply(%d,%s,%s);", reqID, okFlag, payload))
}

type jsonObject json.RawMessage

func decodeArgs(args []json.RawMessage, dst ...any) error {
	if len(args) != len(dst) {
		return rpcErr(localapi.CodeInvalidRequest, "wrong argument count")
	}
	for i, d := range dst {
		switch p := d.(type) {
		case *json.RawMessage:
			if !json.Valid(args[i]) {
				return rpcErr(localapi.CodeInvalidRequest, "invalid JSON argument")
			}
			*p = args[i]
		case *jsonObject:
			t := bytes.TrimSpace(args[i])
			if len(t) < 2 || t[0] != '{' || t[len(t)-1] != '}' || !json.Valid(t) {
				return rpcErr(localapi.CodeInvalidRequest, "argument must be a JSON object")
			}
			*p = jsonObject(args[i])
		default:
			if err := json.Unmarshal(args[i], d); err != nil {
				return rpcErr(localapi.CodeInvalidRequest, "invalid argument type")
			}
		}
	}
	return nil
}

func (m *boardWindowManager) dispatchRPC(a *App, win boardWindow, method string, args []json.RawMessage) (any, error) {
	var profile, scope, s1, s2 string
	var rev int64
	var flag bool
	var raw json.RawMessage
	var obj jsonObject
	if boardScopedMethods[method] {
		if len(args) < 2 {
			return nil, rpcErr(localapi.CodeInvalidRequest, "wrong argument count")
		}
		if err := decodeArgs(args[:2], &profile, &scope); err != nil {
			return nil, err
		}
		if profile != win.profile || scope != win.scope {
			return nil, rpcErr(localapi.CodeForbidden, "board window may access only its own board")
		}
		args = args[2:]
	}
	var err error
	switch method {
	case "Home":
		if err = decodeArgs(args); err == nil {
			return a.Home(), nil
		}
	case "Profiles":
		if err = decodeArgs(args); err == nil {
			reply, rerr := a.Profiles()
			if rerr != nil {
				return nil, rerr
			}
			var own []localapi.Profile
			for _, p := range reply.Data.Profiles {
				if p.ID == win.profile {
					own = append(own, p)
					break
				}
			}
			reply.Data.Profiles = own
			return reply, nil
		}
	case "OpenBoardURL":
		if err = decodeArgs(args, &s1); err == nil {
			return a.OpenBoardURL(s1)
		}
	case "Board":
		if err = decodeArgs(args); err == nil {
			return a.Board(profile, scope)
		}
	case "BoardData":
		if err = decodeArgs(args, &rev, &flag); err == nil {
			return a.BoardData(profile, scope, rev, flag)
		}
	case "SetBoardState":
		if err = decodeArgs(args, &rev, &obj); err == nil {
			return a.SetBoardState(profile, scope, rev, json.RawMessage(obj))
		}
	case "BoardAction":
		if err = decodeArgs(args, &s1, &rev, &s2, &raw); err == nil {
			return a.BoardAction(profile, scope, s1, rev, s2, raw)
		}
	case "BoardFiles":
		if err = decodeArgs(args, &rev, &s1, &s2, &obj); err == nil {
			return a.BoardFiles(profile, scope, rev, s1, s2, json.RawMessage(obj))
		}
	case "AnswerBoardAccess":
		if err = decodeArgs(args, &s1, &s2); err == nil {
			return a.AnswerBoardAccess(profile, scope, s1, s2)
		}
	default:
		return nil, rpcErr(localapi.CodeForbidden, "method not allowed in board window")
	}
	return nil, err
}

type memResponseWriter struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (w *memResponseWriter) Header() http.Header         { return w.header }
func (w *memResponseWriter) WriteHeader(statusCode int)  { w.code = statusCode }
func (w *memResponseWriter) Write(p []byte) (int, error) { return w.buf.Write(p) }
func (w *memResponseWriter) finish() (int, map[string]string, []byte) {
	hdrs := make(map[string]string, len(w.header))
	for k, vals := range w.header {
		if len(vals) > 0 {
			hdrs[k] = strings.Join(vals, ", ")
		}
	}
	return w.code, hdrs, w.buf.Bytes()
}

func plainResp(code int, msg string) (int, map[string]string, []byte) {
	return code, map[string]string{"Content-Type": "text/plain"}, []byte(msg)
}

func (m *boardWindowManager) serveRequest(a *App, winID uint64, method, rawURL string, body []byte) (int, map[string]string, []byte) {
	win, ok := m.lookup(winID)
	if !ok {
		return plainResp(http.StatusNotFound, "window closed")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != boardWindowScheme || u.Host != boardWindowHost {
		return plainResp(http.StatusForbidden, "forbidden")
	}
	escaped := u.EscapedPath()
	w := &memResponseWriter{header: make(http.Header), code: http.StatusOK}
	if strings.HasPrefix(escaped, "/media/") {
		if method != http.MethodGet && method != http.MethodPost {
			return plainResp(http.StatusMethodNotAllowed, "method not allowed")
		}
		if !isOwnBoardMediaPath(escaped, win) {
			return plainResp(http.StatusForbidden, "forbidden")
		}
		req, err := http.NewRequest(method, rawURL, bytes.NewReader(body))
		if err != nil {
			return plainResp(http.StatusBadRequest, "bad request")
		}
		mediaHandler{a}.ServeHTTP(w, req)
		return w.finish()
	}
	if method != http.MethodGet {
		return plainResp(http.StatusMethodNotAllowed, "method not allowed")
	}
	clean := strings.TrimPrefix(path.Clean("/"+u.Path), "/")
	if m.fileServer == nil || strings.Contains(escaped, "..") || clean == "" {
		return plainResp(http.StatusNotFound, "not found")
	}
	if _, err := fs.Stat(m.distFS, clean); err != nil {
		return plainResp(http.StatusNotFound, "not found")
	}
	req, err := http.NewRequest(http.MethodGet, "/"+clean, nil)
	if err != nil {
		return plainResp(http.StatusBadRequest, "bad request")
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	m.fileServer.ServeHTTP(w, req)
	return w.finish()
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

func (a *App) OpenBoardWindow(profile, scope string, prefs BoardWindowPrefs) error {
	if a.boardWindows == nil {
		return errors.New("board windows unavailable")
	}
	_, gen, err := a.current()
	if err != nil {
		return pageError(err)
	}
	return a.boardWindows.open(gen, profile, scope, prefs)
}

func (a *App) SetBoardWindowPrefs(prefs BoardWindowPrefs) {
	if a.boardWindows != nil {
		a.boardWindows.setPrefs(prefs)
	}
}
