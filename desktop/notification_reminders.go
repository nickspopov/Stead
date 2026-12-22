package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// reminderTrigger reports whether u may mean a reminder this window has not
// announced. The event is only a hint: the daemon's lists of shown reminders
// decide, so one that became due while nobody listened is announced when the
// window connects.
func reminderTrigger(u localclient.Update) bool {
	if u.Event == nil {
		return u.State == localclient.StateConnected
	}
	switch u.Event.Kind {
	case localapi.EventReminderDue, localapi.EventResync:
		return true
	case localapi.EventProfileChanged:
		var p localapi.Profile
		return json.Unmarshal(u.Event.Payload, &p) == nil && p.State == "running"
	}
	return false
}

// observeReminders reads the shown reminders after u when notifications are
// on; triggers during a read cause one more. The caller holds App.mu.
func (a *App) observeReminders(u localclient.Update) {
	n := &a.notices
	if !reminderTrigger(u) || !n.enabled {
		return
	}
	n.remindAgain = true
	if !n.reminding {
		n.reminding = true
		go a.announceReminders()
	}
}

func (a *App) announceReminders() {
	n := &a.notices
	failed := false
	for {
		a.mu.Lock()
		client, generation := a.client, a.generation
		if !n.remindAgain || client == nil || a.ctx.Err() != nil {
			n.reminding = false
			a.mu.Unlock()
			return
		}
		n.remindAgain = false
		a.mu.Unlock()
		if a.postReminders(client, generation) || failed {
			failed = false
			continue
		}
		// One retry; after that the next event or connection reads again.
		failed = true
		select {
		case <-a.ctx.Done():
		case <-time.After(2 * time.Second):
		}
		a.mu.Lock()
		n.remindAgain = true
		a.mu.Unlock()
	}
}

// postReminders posts one notification for each showing of a reminder that
// this process has not posted yet; ok is false when a list could not be read.
// A reminder is an owner's request, so Background does not mute it.
func (a *App) postReminders(c *localclient.Client, generation uint64) (ok bool) {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	n := &a.notices
	if n.permission(false) != "authorized" {
		return true
	}
	profiles, err := c.Profiles(ctx)
	if err != nil {
		return false
	}
	ok = true
	for _, p := range profiles.Profiles {
		if p.State != "" && p.State != "running" {
			continue
		}
		list, err := c.Profile(p.ID).Reminders(ctx)
		if err != nil {
			ok = false
			continue
		}
		// The owner could have revoked permission during the read.
		if len(list.Reminders) == 0 || n.permission(false) != "authorized" {
			continue
		}
		a.mu.Lock()
		for _, r := range list.Reminders {
			if a.generation != generation || !n.enabled {
				break
			}
			if !r.ShownAt.After(n.announced[r.ID]) {
				continue
			}
			if n.announced == nil {
				n.announced = map[string]time.Time{}
			}
			n.announced[r.ID] = r.ShownAt
			title, body := p.Name, "Reminder"
			if title == "" {
				title = "Stead"
			}
			if n.previews && !n.failed && previewsSupported() {
				if name := previewTitle(slackTitleMention.ReplaceAllString(r.Title, "")); name != "" {
					title += " · " + name
				}
				if text := capGraphemes(oneLine(r.Text), previewTextGraphemes, false); text != "" {
					body = "Reminder: " + text
				}
			}
			target := noticeTarget{Generation: generation, ProfileID: p.ID, ConversationID: r.ConversationID}
			reading := n.reading == target
			target.reminder = true
			token := rand.Text()
			n.addRoute(token, target)
			n.post(token, title, body, reading)
		}
		a.mu.Unlock()
	}
	return ok
}
