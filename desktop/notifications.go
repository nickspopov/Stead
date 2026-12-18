package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Only the opt-in survives a launch. Notification Center sees a random
// identifier, never a path, conversation id, error or message preview.
type noticeTarget struct {
	Generation     uint64 `json:"generation"`
	ProfileID      string `json:"profile_id"`
	ConversationID string `json:"conversation_id"`
}

type notificationState struct {
	Enabled bool   `json:"enabled"`
	Status  string `json:"status"`
}

// Protected by App.mu. Never hold it while waiting for macOS.
type notifications struct {
	change          uint64
	path            string
	permission      func(bool) string
	post            func(string, string, string, bool)
	enabled, failed bool
	reading         noticeTarget
	profiles        map[string]string
	routes          map[string]noticeTarget
	order           []string
}

func (n *notifications) init(configPath string) {
	n.path = configPath + ".notifications"
	n.permission = notificationPermission
	n.post = postNotification
	data, _ := os.ReadFile(n.path)
	n.enabled = string(data) == "on"
}

func (n *notifications) resetHome() {
	n.reading = noticeTarget{}
	n.profiles = nil
	n.routes, n.order = nil, nil
}

func (a *App) NotificationStatus() notificationState {
	n := &a.notices
	status := n.permission(false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if n.failed && status == "authorized" {
		status = "unavailable"
	}
	return notificationState{n.enabled, status}
}

// SetNotifications is the only permission request path, called by the
// Settings control. A refusal never creates a new opt-in.
func (a *App) SetNotifications(enable bool) (notificationState, error) {
	n := &a.notices
	a.mu.Lock()
	n.change++
	change := n.change
	status := "off"
	if enable {
		a.mu.Unlock()
		status = n.permission(true)
		a.mu.Lock()
	}
	defer a.mu.Unlock()
	// A late OS response cannot undo a later opt-out or shutdown.
	if change != n.change || (enable && status != "authorized") {
		return notificationState{n.enabled, status}, nil
	}
	if enable {
		if err := os.MkdirAll(filepath.Dir(n.path), 0700); err != nil {
			return notificationState{}, errors.New("cannot save notification preference")
		}
		if err := os.WriteFile(n.path, []byte("on"), 0600); err != nil {
			return notificationState{}, errors.New("cannot save notification preference")
		}
	} else if err := os.Remove(n.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return notificationState{}, errors.New("cannot save notification preference")
	}
	n.enabled, n.failed = enable, false
	if !enable {
		n.routes, n.order = nil, nil
	}
	return notificationState{enable, status}, nil
}

func (a *App) ReadingChat(generation uint64, profile, conversation string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if generation == a.generation {
		a.notices.reading = noticeTarget{generation, profile, conversation}
	}
}

func (a *App) notificationFailure() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.notices.enabled {
		a.notices.failed = true
	}
}

func (a *App) notificationClick(token string) {
	a.mu.Lock()
	target, ok := a.notices.routes[token]
	delete(a.notices.routes, token)
	a.mu.Unlock()
	if ok {
		runtime.EventsEmit(a.ctx, "stead:notification", target)
	}
}

func (n *notifications) profileChanged(p localapi.Profile) {
	if p.State == localapi.ProfileArchived {
		delete(n.profiles, p.ID)
		for token, t := range n.routes {
			if t.ProfileID == p.ID {
				delete(n.routes, token)
			}
		}
		return
	}
	if n.profiles == nil {
		n.profiles = make(map[string]string)
	}
	n.profiles[p.ID] = p.Name
}

// Subscribe carries live events only. Lists, snapshots, resyncs and history
// never enter this decision, even while the web view is suspended.
func noticeBody(e *localapi.Event) string {
	switch e.Kind {
	case localapi.EventRunFinished:
		var p localapi.RunPayload
		if json.Unmarshal(e.Payload, &p) == nil && p.RunID != "" {
			if p.Notice == "reply" && p.Status == "completed" {
				return "New reply"
			}
			if p.Notice == "failed" && p.Status == "failed" {
				return "Run failed"
			}
		}
	case localapi.EventResidentReply:
		var p localapi.ResidentReplyPayload
		if json.Unmarshal(e.Payload, &p) == nil && p.Audience == "local" && ((p.Kind == "message" && p.ActionID != "") || (p.Kind == "final" && p.MessageID > 0)) {
			return "New reply"
		}
	}
	return ""
}

func (n *notifications) observe(generation uint64, e *localapi.Event) {
	if e == nil || e.ProfileID == "" {
		return
	}
	if e.Kind == localapi.EventProfileChanged {
		var p localapi.Profile
		if json.Unmarshal(e.Payload, &p) == nil && p.ID == e.ProfileID {
			n.profileChanged(p)
		}
		return
	}
	if !n.enabled || e.ConversationID == "" {
		return
	}
	body := noticeBody(e)
	if body == "" {
		return
	}
	title := n.profiles[e.ProfileID]
	if title == "" {
		title = "Stead"
	}
	target := noticeTarget{generation, e.ProfileID, e.ConversationID}
	if n.routes == nil {
		n.routes = make(map[string]noticeTarget)
	}
	// Bound click state even when macOS suppresses or dismisses a banner.
	if len(n.order) == 256 {
		delete(n.routes, n.order[0])
		n.order = n.order[1:]
	}
	token := rand.Text()
	n.routes[token] = target
	n.order = append(n.order, token)
	n.post(token, title, body, n.reading == target)
}
