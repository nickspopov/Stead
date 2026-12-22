package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

// Only the opt-in survives a launch. Notification Center sees a random
// identifier for navigation, never a path or conversation id.
type noticeTarget struct {
	Generation     uint64 `json:"generation"`
	ProfileID      string `json:"profile_id"`
	ConversationID string `json:"conversation_id"`
	// reminder keeps the route when the conversation moves to Background.
	reminder bool
}

// Protected by App.mu. Never hold it while waiting for macOS.
type notifications struct {
	change          uint64
	path            string
	permission      func(bool) string
	post            func(string, string, string, bool)
	enabled, failed bool
	previews        bool
	previewCtx      context.Context
	cancelPreview   context.CancelFunc
	pending         int
	reading         noticeTarget
	profiles        map[string]string
	routes          map[string]noticeTarget
	order           []string
	// seenWait is how long a banner waits for another device to report the item seen.
	seenWait time.Duration
	// announced is the last posted showing (its time) of each reminder.
	announced map[string]time.Time
	// reminding: a read of the shown reminders runs; remindAgain asks for one more.
	reminding, remindAgain bool
}

func (n *notifications) resetHome() {
	n.cancelPreviews()
	n.reading = noticeTarget{}
	n.profiles = nil
	n.routes, n.order = nil, nil
}

func (a *App) ReadingChat(generation uint64, profile, conversation string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if generation == a.generation {
		a.notices.reading = noticeTarget{Generation: generation, ProfileID: profile, ConversationID: conversation}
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

// addRoute bounds click state even when macOS suppresses or dismisses a banner.
func (n *notifications) addRoute(token string, target noticeTarget) {
	if n.routes == nil {
		n.routes = make(map[string]noticeTarget)
	}
	if len(n.order) == 256 {
		delete(n.routes, n.order[0])
		n.order = n.order[1:]
	}
	n.routes[token] = target
	n.order = append(n.order, token)
}

func (n *notifications) cancelConversation(profile, conversation string) {
	for token, t := range n.routes {
		if t.ProfileID == profile && t.ConversationID == conversation && !t.reminder {
			delete(n.routes, token)
		}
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
func parseNotice(e *localapi.Event) liveNotice {
	switch e.Kind {
	case localapi.EventRunFinished:
		var p localapi.RunPayload
		if json.Unmarshal(e.Payload, &p) == nil && p.RunID != "" && !p.Background {
			if p.Notice == "reply" && p.Status == "completed" {
				return liveNotice{run: p.RunID}
			}
			if p.Notice == "failed" && p.Status == "failed" {
				return liveNotice{run: p.RunID, failed: true}
			}
		}
	case localapi.EventResidentReply:
		var p localapi.ResidentReplyPayload
		if json.Unmarshal(e.Payload, &p) == nil && p.Audience == localapi.AudienceLocal && p.RunID != "" &&
			((p.Kind == localapi.ChatMessage && p.ActionID != "" && p.ActionSeq > 0) || (p.Kind == localapi.ChatFinal && p.MessageID > 0)) {
			return liveNotice{run: p.RunID, reply: &p}
		}
	}
	return liveNotice{}
}

func (a *App) observeNotice(generation uint64, e *localapi.Event) {
	n := &a.notices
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
	if e.Kind == localapi.EventSnapshotInvalidate && e.ConversationID != "" {
		var p localapi.InvalidatePayload
		if json.Unmarshal(e.Payload, &p) == nil && p.Reason == "background_enabled" {
			n.cancelConversation(e.ProfileID, e.ConversationID)
		}
		return
	}
	if !n.enabled || e.ConversationID == "" {
		return
	}
	event := parseNotice(e)
	if event.run == "" {
		return
	}
	title := n.profiles[e.ProfileID]
	if title == "" {
		title = "Stead"
	}
	target := noticeTarget{Generation: generation, ProfileID: e.ProfileID, ConversationID: e.ConversationID}
	token := rand.Text()
	n.addRoute(token, target)
	if n.previewCtx == nil {
		n.previewCtx, n.cancelPreview = context.WithCancel(a.ctx)
	}
	var client *localclient.Client
	if a.client != nil {
		client = a.client.Profile(e.ProfileID)
	}
	go a.prepareNotice(n.previewCtx, client, token, target, title, event)
}

// prepareNotice gives another device that shows the conversation the time to
// report what it rendered, then posts event unless the owner has seen it.
func (a *App) prepareNotice(scope context.Context, c *localclient.Client, token string, target noticeTarget, agent string, event liveNotice) {
	n := &a.notices
	if c != nil && n.permission(false) == "authorized" {
		select {
		case <-scope.Done():
		case <-time.After(n.seenWait):
		}
	}
	// Bound concurrent content reads, not alerts. Bursts still get
	// permission-checked generic banners instead of queuing stale previews.
	a.mu.Lock()
	preview := n.previews && !n.failed && c != nil && n.pending < 8 && previewsSupported()
	if preview {
		n.pending++
	}
	a.mu.Unlock()
	a.preparePreview(scope, c, preview, token, target, agent, event)
}

// seen asks the host whether the owner has seen this very item. A host that
// cannot tell, an older one included, does not silence it.
func (e liveNotice) seen(ctx context.Context, c *localclient.Client, conversation string) bool {
	var message, action int64
	if e.reply != nil {
		message, action = e.reply.MessageID, e.reply.ActionSeq
	}
	seen, err := c.ItemSeen(ctx, conversation, e.run, message, action)
	return err == nil && seen
}
