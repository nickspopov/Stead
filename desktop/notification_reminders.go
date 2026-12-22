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
// announced, and in which profile ("" for all of them). The event is only a
// hint: the daemon's list of shown reminders decides, so one that became due
// while nobody listened is announced when the window connects.
func reminderTrigger(u localclient.Update) (profile string, ok bool) {
	if u.State == localclient.StateConnected {
		return "", true
	}
	if u.Event == nil {
		return "", false
	}
	switch u.Event.Kind {
	case localapi.EventReminderDue, localapi.EventResync:
		return u.Event.ProfileID, true
	case localapi.EventProfileChanged:
		var p localapi.Profile
		return u.Event.ProfileID, json.Unmarshal(u.Event.Payload, &p) == nil && p.State == "running"
	}
	return "", false
}

// observeReminders starts a read of the shown reminders after u when
// notifications are on. The caller holds App.mu.
func (a *App) observeReminders(generation uint64, u localclient.Update) {
	profile, ok := reminderTrigger(u)
	if !ok || !a.notices.enabled || a.client == nil {
		return
	}
	go a.announceReminders(a.client, generation, profile)
}

// announceReminders posts one notification for each showing of a reminder
// that this process has not posted yet. A reminder is an owner's request, so
// Background does not mute it.
func (a *App) announceReminders(c *localclient.Client, generation uint64, only string) {
	ctx, cancel := context.WithTimeout(a.ctx, 10*time.Second)
	defer cancel()
	n := &a.notices
	if n.permission(false) != "authorized" {
		return
	}
	profiles, err := c.Profiles(ctx)
	if err != nil {
		return // the next connection reads again
	}
	for _, p := range profiles.Profiles {
		if only != "" && p.ID != only || p.State != "" && p.State != "running" {
			continue
		}
		list, err := c.Profile(p.ID).Reminders(ctx)
		if err != nil {
			continue
		}
		a.mu.Lock()
		for _, r := range list.Reminders {
			if a.generation != generation || !n.enabled {
				break
			}
			if n.announced[r.ID] == r.Revision {
				continue
			}
			if n.announced == nil {
				n.announced = map[string]int64{}
			}
			n.announced[r.ID] = r.Revision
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
}
