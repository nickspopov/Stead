package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type notificationState struct {
	Enabled  bool   `json:"enabled"`
	Status   string `json:"status"`
	Previews bool   `json:"previews"`
}

// notificationPreference is the saved file. Earlier versions wrote "on" and
// read anything else as off, so a downgrade turns notifications off.
type notificationPreference struct {
	Enabled  bool `json:"enabled"`
	Previews bool `json:"previews"`
}

func (n *notifications) init(configPath string) {
	n.path = configPath + ".notifications"
	n.permission = notificationPermission
	n.post = postNotification
	n.seenWait = 1500 * time.Millisecond
	data, err := os.ReadFile(n.path)
	if errors.Is(err, os.ErrNotExist) {
		// Never chosen: the Settings control offers previews before the
		// first Enable, with the disclosure beside it.
		n.previews = true
		return
	}
	if string(data) == "on" {
		n.enabled = true
		return
	}
	var p notificationPreference
	if json.Unmarshal(data, &p) == nil {
		n.enabled, n.previews = p.Enabled, p.Previews
	}
}

func (n *notifications) save(enabled, previews bool) error {
	data, _ := json.Marshal(notificationPreference{enabled, previews})
	if err := os.MkdirAll(filepath.Dir(n.path), 0700); err != nil {
		return errors.New("cannot save notification preference")
	}
	if err := os.WriteFile(n.path, data, 0600); err != nil {
		return errors.New("cannot save notification preference")
	}
	return nil
}

func (a *App) NotificationStatus() notificationState {
	n := &a.notices
	status := n.permission(false)
	a.mu.Lock()
	defer a.mu.Unlock()
	if n.failed && status == "authorized" {
		status = "unavailable"
	}
	return notificationState{n.enabled, status, n.previews}
}

// SetNotifications is the only permission request path, called by the
// Settings control. A refusal never creates a new opt-in.
func (a *App) SetNotifications(enable bool) (notificationState, error) {
	n := &a.notices
	a.mu.Lock()
	n.change++
	n.cancelPreviews()
	change := n.change
	status := "off"
	if enable {
		a.mu.Unlock()
		status = n.permission(true)
		a.mu.Lock()
	}
	defer a.mu.Unlock()
	// A late OS response cannot undo a later opt-out, preview change or shutdown.
	if change != n.change || (enable && status != "authorized") {
		return notificationState{n.enabled, status, n.previews}, nil
	}
	// An opt-out holds for this launch even when it cannot be saved.
	if !enable {
		n.enabled, n.routes, n.order = false, nil, nil
	}
	if err := n.save(enable, n.previews); err != nil {
		return notificationState{}, err
	}
	n.enabled, n.failed = enable, false
	return notificationState{enable, status, n.previews}, nil
}

// SetNotificationPreviews never asks macOS. It also cancels a pending Enable,
// so the Settings control offers it only while no request is pending.
func (a *App) SetNotificationPreviews(previews bool) (notificationState, error) {
	n := &a.notices
	a.mu.Lock()
	n.change++
	n.cancelPreviews()
	n.previews = n.previews && previews
	err := n.save(n.enabled, previews)
	if err == nil {
		n.previews = previews
	}
	a.mu.Unlock()
	if err != nil {
		return notificationState{}, err
	}
	return a.NotificationStatus(), nil
}
