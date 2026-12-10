package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	historyMessages     = 50
	historyMessageBytes = 2000
	historyTotalBytes   = 48 * 1024
	historyTimeout      = 10 * time.Second
)

// identity returns the bot's own user and bot IDs so thread history can exclude its messages.
// Until auth.test succeeds, every call retries it.
func (s *Service) identity(ctx context.Context) (user, bot string) {
	s.identityMu.Lock()
	defer s.identityMu.Unlock()
	if s.botUser == "" && s.botID == "" {
		out, err := s.api(ctx, "auth.test", s.cfg.BotToken, map[string]any{})
		if err != nil {
			msg := "Slack auth.test failed; own messages may appear in thread history: " + safeAPIError(err)
			s.warning(msg)
			fmt.Fprintln(os.Stderr, msg)
			return "", ""
		}
		json.Unmarshal(out["user_id"], &s.botUser)
		json.Unmarshal(out["bot_id"], &s.botID)
	}
	return s.botUser, s.botID
}

// inputContext returns the text placed before an inbound message for conversation: thread
// history for a channel thread (D6) and a one-line location header (D5). It runs in
// foreground after claim, never on the acknowledgement path.
func (s *Service) inputContext(ctx context.Context, e inbound, conversation string) string {
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	if e.Direct {
		return "[Slack: DM]\n"
	}
	thread := e.Thread
	if thread == "" {
		thread = e.TS
	}
	var out string
	if e.Thread != "" && e.SourceSeq == 0 {
		out = s.threadHistory(ctx, e, conversation)
	}
	channel := e.Channel
	if name := s.channelName(ctx, e.Channel); name != "" {
		channel = fmt.Sprintf("#%s (%s)", name, e.Channel)
	}
	role := "peer"
	if e.User == s.cfg.OwnerUserID {
		role = "owner"
	}
	return out + fmt.Sprintf("[Slack: %s, thread %s, from <@%s> (%s)]\n", channel, thread, e.User, role)
}

type historyMessage struct {
	TS       string `json:"ts"`
	User     string `json:"user"`
	BotID    string `json:"bot_id"`
	Username string `json:"username"`
	Text     string `json:"text"`
	Files    []struct {
		Name string `json:"name"`
	} `json:"files"`
}

// threadHistory lists the thread's messages after the later of its seen_ts and the newest
// input the agent already has, minus the messages conversation itself posted.
func (s *Service) threadHistory(ctx context.Context, e inbound, conversation string) string {
	seen, err := s.ledger.seen(ctx, threadKey(e))
	if err != nil {
		return "(thread history unavailable: ledger_error)\n"
	}
	given, err := s.ledger.given(ctx, e)
	if err != nil {
		return "(thread history unavailable: ledger_error)\n"
	}
	if tsAfter(given, seen) {
		seen = given
	}
	botUser, botID := s.identity(ctx)
	var messages []historyMessage
	cursor, omitted := "", 0
	for {
		params := url.Values{"channel": {e.Channel}, "ts": {e.Thread}, "limit": {"200"}}
		if seen != "" {
			params.Set("oldest", seen)
		}
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		out, err := s.api(ctx, "conversations.replies", s.cfg.BotToken, params)
		if err != nil {
			return "(thread history unavailable: " + safeAPIError(err) + ")\n"
		}
		var page []historyMessage
		var meta struct {
			NextCursor string `json:"next_cursor"`
		}
		json.Unmarshal(out["messages"], &page)
		json.Unmarshal(out["response_metadata"], &meta)
		for _, m := range page {
			if !tsAfter(m.TS, seen) || !tsAfter(e.TS, m.TS) {
				continue
			}
			// This app's messages are the conversation's own unless another conversation posted them.
			if (botUser != "" && m.User == botUser) || (botID != "" && m.BotID == botID) {
				by, err := s.ledger.postedBy(ctx, e.Channel, m.TS)
				if err != nil {
					return "(thread history unavailable: ledger_error)\n"
				}
				if by == "" || by == conversation {
					continue
				}
			}
			messages = append(messages, m)
		}
		if len(messages) > historyMessages {
			omitted += len(messages) - historyMessages
			messages = append([]historyMessage(nil), messages[len(messages)-historyMessages:]...)
		}
		if meta.NextCursor == "" {
			break
		}
		cursor = meta.NextCursor
	}
	if len(messages) == 0 {
		return ""
	}
	lines := make([]string, len(messages))
	for i, m := range messages {
		lines[i] = s.historyLine(ctx, m)
	}
	open := fmt.Sprintf("<slack_thread_history channel=%q thread=%q>\n", e.Channel, e.Thread)
	const closing = "</slack_thread_history>\n"
	size := len(open) + len(closing) + totalBytes(lines)
	for size+len(omission(omitted)) > historyTotalBytes {
		size -= len(lines[0])
		lines = lines[1:]
		omitted++
	}
	return open + omission(omitted) + strings.Join(lines, "") + closing
}

func omission(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("(%d earlier messages omitted)\n", n)
}

// xmlText escapes untrusted Slack data so it cannot form the history delimiter.
// Slack's own &amp; &lt; &gt; escapes are undone first so text is escaped exactly once.
var (
	slackUnescape = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
	xmlEscape     = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;")
)

func (s *Service) historyLine(ctx context.Context, m historyMessage) string {
	who := "bot " + xmlEscape.Replace(m.BotID)
	if m.Username != "" {
		who = "bot " + xmlEscape.Replace(m.Username)
	}
	if m.User != "" {
		who = "<@" + xmlEscape.Replace(m.User) + ">"
		if name := s.userName(ctx, m.User); name != "" {
			who += " (" + xmlEscape.Replace(name) + ")"
		}
	}
	text := slackUnescape.Replace(m.Text)
	for _, f := range m.Files {
		text += " [file: " + f.Name + "]"
	}
	// Continuation lines are indented so message text cannot forge another entry.
	text = clipBytes(strings.ReplaceAll(xmlEscape.Replace(text), "\n", "\n  "), historyMessageBytes)
	return fmt.Sprintf("[%s] %s: %s\n", tsTime(m.TS), who, text)
}

func totalBytes(lines []string) int {
	n := 0
	for _, line := range lines {
		n += len(line)
	}
	return n
}

// clipBytes clips s to at most n bytes including the ellipsis, at a rune boundary.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	n -= len("…")
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func tsTime(ts string) string {
	var sec int64
	fmt.Sscanf(ts, "%d", &sec)
	return time.Unix(sec, 0).Local().Format("2006-01-02 15:04 MST")
}

// tsAfter reports whether Slack timestamp a is later than b. Slack timestamps share a
// fixed-width fraction, so length then lexical order is numeric order. Empty is earliest.
func tsAfter(a, b string) bool {
	return len(a) > len(b) || (len(a) == len(b) && a > b)
}

func (s *Service) channelName(ctx context.Context, id string) string {
	return s.cachedName(ctx, s.channelNames, id, "conversations.info", url.Values{"channel": {id}}, func(out map[string]json.RawMessage) string {
		var c struct {
			Name string `json:"name"`
		}
		json.Unmarshal(out["channel"], &c)
		return c.Name
	})
}

func (s *Service) userName(ctx context.Context, id string) string {
	return s.cachedName(ctx, s.userNames, id, "users.info", url.Values{"user": {id}}, func(out map[string]json.RawMessage) string {
		var u struct {
			Name    string `json:"name"`
			Profile struct {
				DisplayName string `json:"display_name"`
				RealName    string `json:"real_name"`
			} `json:"profile"`
		}
		json.Unmarshal(out["user"], &u)
		if u.Profile.DisplayName != "" {
			return u.Profile.DisplayName
		}
		if u.Profile.RealName != "" {
			return u.Profile.RealName
		}
		return u.Name
	})
}

// cachedName caches successful lookups for the process lifetime; failures are retried later.
func (s *Service) cachedName(ctx context.Context, cache map[string]string, id, method string, params url.Values, name func(map[string]json.RawMessage) string) string {
	s.namesMu.Lock()
	cached, ok := cache[id]
	s.namesMu.Unlock()
	if ok {
		return cached
	}
	out, err := s.api(ctx, method, s.cfg.BotToken, params)
	if err != nil {
		return ""
	}
	value := name(out)
	s.namesMu.Lock()
	cache[id] = value
	s.namesMu.Unlock()
	return value
}
