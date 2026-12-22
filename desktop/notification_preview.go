package main

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/localapi"
	"github.com/nickspopov/stead/internal/localclient"
)

// The event identifies exactly one committed run or visible Resident item.
// Its content is read privately, never sent through the window event bridge.
type liveNotice struct {
	run    string
	failed bool
	reply  *localapi.ResidentReplyPayload
}

func (e liveNotice) generic() string {
	if e.failed {
		return "Run failed"
	}
	return "New reply"
}

func (n *notifications) cancelPreviews() {
	if n.cancelPreview != nil {
		n.cancelPreview()
		n.previewCtx, n.cancelPreview = nil, nil
	}
	invalidatePendingNotifications()
}

// preparePreview runs off the subscription and window threads. Only an
// authorized, still-current opt-in can release content to Notification Center.
func (a *App) preparePreview(scope context.Context, c *localclient.Client, preview bool, token string, target noticeTarget, agent string, event liveNotice) {
	n := &a.notices
	ctx, cancel := context.WithTimeout(scope, 3*time.Second)
	defer cancel()
	var title, text string
	var suppressed bool
	authorized := scope.Err() == nil && n.permission(false) == "authorized"
	if authorized && preview && ctx.Err() == nil {
		title, text, suppressed = event.preview(ctx, c, target.ConversationID)
	}
	// Last, so that nothing read during the wait or the preview is announced.
	if authorized && c != nil {
		ask, cancel := context.WithTimeout(scope, 3*time.Second)
		suppressed = suppressed || event.seen(ask, c, target.ConversationID)
		cancel()
		// The owner could have revoked permission during the socket reads.
		authorized = scope.Err() == nil && n.permission(false) == "authorized"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if preview {
		n.pending--
	}
	if suppressed || !authorized || scope.Err() != nil || n.routes[token] != target || !n.enabled {
		delete(n.routes, token)
		return
	}
	body := event.generic()
	if n.previews && !n.failed && ctx.Err() == nil && title != "" {
		agent += " · " + title
		if text != "" {
			body = text
		}
	}
	n.post(token, agent, body, n.reading == target)
}

// As in the sidebar, a raw Slack mention is not a useful conversation name.
var slackTitleMention = regexp.MustCompile(`<@[A-Z0-9]+>\s*|<@[A-Z0-9]*…?$`)

func (e liveNotice) preview(ctx context.Context, c *localclient.Client, conv string) (string, string, bool) {
	if p := e.reply; p != nil {
		key := "f:" + strconv.FormatInt(p.MessageID, 10)
		if p.Kind == localapi.ChatMessage {
			key = "a:" + strconv.FormatInt(p.ActionSeq, 10)
		}
		page, err := c.ChatAround(ctx, conv, key, 1)
		if err != nil || page.ConversationID != conv || len(page.Items) != 1 {
			return "", "", false
		}
		item := page.Items[0]
		if item.Key != key || item.RunID != e.run || item.Kind != p.Kind || item.Audience != localapi.AudienceLocal ||
			item.MessageID != p.MessageID || item.ActionID != p.ActionID || item.ActionSeq != p.ActionSeq {
			return "", "", false
		}
		if len(item.Artifacts) > 0 && (item.Text == nil || strings.TrimSpace(item.Text.Text) == "") {
			return "Resident", "Sent media", false
		}
		t, b := replyPreview("Resident", item.Text)
		return t, b, false
	}
	v, err := c.NotificationPreview(ctx, conv, e.run)
	if err != nil || v.ConversationID != conv || v.RunID != e.run || (v.Origin != localapi.OriginLocal && v.Origin != localapi.OriginSlack) {
		return "", "", false
	}
	if v.Background {
		return "", "", true
	}
	title := v.Title
	if v.Resident {
		title = "Resident"
	} else if v.Origin == localapi.OriginSlack {
		title = slackTitleMention.ReplaceAllString(title, "")
	}
	if v.Status == "failed" && e.failed {
		return previewTitle(title), "", false
	}
	if v.Status != "completed" || e.failed || v.Resident {
		return "", "", false
	}
	t, b := replyPreview(previewTitle(title), v.Text)
	return t, b, false
}

func replyPreview(title string, raw *localapi.BoundedText) (string, string) {
	if title == "" || raw == nil {
		return "", ""
	}
	text := previewText(raw.Text, raw.Truncated)
	if text == "" {
		return "", ""
	}
	return title, text
}
