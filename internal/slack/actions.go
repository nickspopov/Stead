package slack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	textBytes      = 4000
	resultBudget   = 200 * 1024 // leaves headroom under the 256 KiB host result bound
	directoryTTL   = 10 * time.Minute
	maxMembers     = 1000
	directoryLimit = 200
)

type slackMethod struct {
	write bool
	run   func(s *Service, ctx context.Context, conversation string, args json.RawMessage) (any, error)
}

var slackMethods = map[string]slackMethod{
	"slack.whereami":         {false, (*Service).whereami},
	"slack.thread":           {false, (*Service).thread},
	"slack.history":          {false, (*Service).history},
	"slack.channels":         {false, (*Service).channels},
	"slack.members":          {false, (*Service).members},
	"slack.users":            {false, (*Service).users},
	"slack.user":             {false, (*Service).user},
	"slack.permalink":        {false, (*Service).permalinkCall},
	"slack.canvas_read":      {false, (*Service).canvasRead},
	"slack.canvas_sections":  {false, (*Service).canvasSections},
	"slack.list_items":       {false, (*Service).listItems},
	"slack.list_info":        {false, (*Service).listInfoCall},
	"slack.post":             {true, (*Service).post},
	"slack.edit":             {true, (*Service).edit},
	"slack.delete":           {true, (*Service).deleteMessage},
	"slack.react":            {true, (*Service).react},
	"slack.canvas_create":    {true, (*Service).canvasCreate},
	"slack.canvas_edit":      {true, (*Service).canvasEdit},
	"slack.canvas_share":     {true, (*Service).canvasShare},
	"slack.canvas_delete":    {true, (*Service).canvasDelete},
	"slack.list_create":      {true, (*Service).listCreate},
	"slack.list_add":         {true, (*Service).listAdd},
	"slack.list_update":      {true, (*Service).listUpdate},
	"slack.list_delete_item": {true, (*Service).listDeleteItem},
	"slack.list_share":       {true, (*Service).listShare},
}

// Call runs one model-visible slack.* method synchronously with the bot token.
// write states that the host classified method as a write and already refused child callers.
func (s *Service) Call(ctx context.Context, conversation, method string, args json.RawMessage, write bool) (json.RawMessage, error) {
	m, ok := slackMethods[method]
	if !ok {
		return nil, fmt.Errorf("unknown Slack method %s", method)
	}
	if m.write != write {
		return nil, fmt.Errorf("%s: host write classification mismatch", method)
	}
	out, err := m.run(s, ctx, conversation, args)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", method, err)
	}
	return json.Marshal(out)
}

func decodeArgs(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		raw = json.RawMessage("{}")
	}
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return fmt.Errorf("invalid arguments: %v", err)
	}
	return nil
}

// slackCall wraps api so the model sees the Slack method and error code, never the token.
func (s *Service) slackCall(ctx context.Context, method string, payload any) (map[string]json.RawMessage, error) {
	out, err := s.api(ctx, method, s.cfg.BotToken, payload)
	var ae *apiError
	if errors.As(err, &ae) {
		if ae.RetryAfter > 0 {
			return nil, fmt.Errorf("%s failed: %s (retry_after=%ds)", method, ae.Code, ae.RetryAfter)
		}
		return nil, fmt.Errorf("%s failed: %s", method, ae.Code)
	}
	return out, err
}

func field[T any](out map[string]json.RawMessage, key string) T {
	var v T
	json.Unmarshal(out[key], &v)
	return v
}

func nextCursor(out map[string]json.RawMessage) string {
	return field[struct {
		NextCursor string `json:"next_cursor"`
	}](out, "response_metadata").NextCursor
}

// budget keeps list results under resultBudget; items that do not fit are dropped and reported.
type budget struct {
	used      int
	truncated bool
}

func (b *budget) fits(v any) bool {
	data, _ := json.Marshal(v)
	if b.truncated || b.used+len(data) > resultBudget {
		b.truncated = true
		return false
	}
	b.used += len(data)
	return true
}

// clipEncoded returns the longest prefix of s whose JSON string encoding fits max bytes.
func clipEncoded(s string, max int) (string, bool) {
	if encodedLen(s) <= max {
		return s, false
	}
	lo, hi := 0, len(s)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if encodedLen(clipBytes(s, mid)) <= max {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return clipBytes(s, lo), true
}

func encodedLen(s string) int {
	data, _ := json.Marshal(s)
	return len(data)
}

// resolveChannel accepts a conversation ID, #name, or a user ID meaning the DM with that user.
func (s *Service) resolveChannel(ctx context.Context, channel string) (string, error) {
	switch {
	case channel == "":
		return "", errors.New("channel required")
	case strings.HasPrefix(channel, "#"):
		name := strings.TrimPrefix(channel, "#")
		cursor := ""
		for {
			q := url.Values{"types": {"public_channel,private_channel"}, "exclude_archived": {"true"}, "limit": {"1000"}}
			if cursor != "" {
				q.Set("cursor", cursor)
			}
			out, err := s.slackCall(ctx, "conversations.list", q)
			if err != nil {
				return "", err
			}
			for _, c := range field[[]rawChannel](out, "channels") {
				if c.Name == name {
					return c.ID, nil
				}
			}
			if cursor = nextCursor(out); cursor == "" {
				return "", fmt.Errorf("channel %s not found or not visible to Stead", channel)
			}
		}
	case strings.HasPrefix(channel, "U") || strings.HasPrefix(channel, "W"):
		out, err := s.slackCall(ctx, "conversations.open", map[string]any{"users": channel})
		if err != nil {
			return "", err
		}
		return field[rawChannel](out, "channel").ID, nil
	}
	return channel, nil
}

type rawChannel struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	IsPrivate  bool   `json:"is_private"`
	IsMember   bool   `json:"is_member"`
	NumMembers int    `json:"num_members"`
	Topic      struct {
		Value string `json:"value"`
	} `json:"topic"`
	Purpose struct {
		Value string `json:"value"`
	} `json:"purpose"`
}

func (s *Service) whereami(ctx context.Context, conversation string, args json.RawMessage) (any, error) {
	if err := decodeArgs(args, &struct{}{}); err != nil {
		return nil, err
	}
	rows, err := s.ledger.db.QueryContext(ctx, `SELECT channel,thread,reply_only FROM routes WHERE conversation=? ORDER BY rowid`, conversation)
	if err != nil {
		return nil, err
	}
	type place struct {
		Channel     string `json:"channel"`
		ChannelName string `json:"channel_name,omitempty"`
		Thread      string `json:"thread,omitempty"`
		ReplyOnly   bool   `json:"reply_only,omitempty"`
	}
	var places []place
	for rows.Next() {
		var p place
		if err := rows.Scan(&p.Channel, &p.Thread, &p.ReplyOnly); err != nil {
			rows.Close()
			return nil, err
		}
		if strings.HasPrefix(p.Channel, "D") {
			p.Thread = ""
		}
		places = append(places, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	b := budget{}
	routes := []place{}
	for _, p := range places {
		if !strings.HasPrefix(p.Channel, "D") {
			p.ChannelName = s.channelName(ctx, p.Channel)
		}
		if !b.fits(p) {
			break
		}
		routes = append(routes, p)
	}
	return map[string]any{"routes": routes, "truncated": b.truncated}, nil
}

type rawMessage struct {
	TS         string `json:"ts"`
	User       string `json:"user"`
	BotID      string `json:"bot_id"`
	Username   string `json:"username"`
	BotProfile struct {
		Name string `json:"name"`
	} `json:"bot_profile"`
	Text  string `json:"text"`
	Files []struct {
		Name string `json:"name"`
	} `json:"files"`
	ReplyCount int    `json:"reply_count"`
	ThreadTS   string `json:"thread_ts"`
}

type message struct {
	TS         string   `json:"ts"`
	User       string   `json:"user,omitempty"`
	UserName   string   `json:"user_name,omitempty"`
	Bot        bool     `json:"bot"`
	Text       string   `json:"text"`
	Files      []string `json:"files,omitempty"`
	ReplyCount int      `json:"reply_count,omitempty"`
}

func (s *Service) messages(ctx context.Context, channel, method string, q url.Values) (any, error) {
	out, err := s.slackCall(ctx, method, q)
	if err != nil {
		return nil, err
	}
	b := budget{}
	list := []message{}
	for _, m := range field[[]rawMessage](out, "messages") {
		msg := message{TS: m.TS, User: m.User, Bot: m.BotID != "", Text: clipBytes(m.Text, textBytes), ReplyCount: m.ReplyCount}
		if m.User != "" {
			msg.UserName = s.userName(ctx, m.User)
		} else if m.BotProfile.Name != "" {
			msg.UserName = m.BotProfile.Name
		} else {
			msg.UserName = m.Username
		}
		for _, f := range m.Files {
			msg.Files = append(msg.Files, f.Name)
		}
		if !b.fits(msg) {
			break
		}
		list = append(list, msg)
	}
	result := map[string]any{"channel": channel, "messages": list, "truncated": b.truncated}
	// A cursor after a budget cut would skip the dropped messages.
	if cursor := nextCursor(out); cursor != "" && !b.truncated {
		result["next_cursor"] = cursor
	}
	return result, nil
}

func pageQuery(q url.Values, limit int, cursor string) url.Values {
	q.Set("limit", strconv.Itoa(limit))
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	return q
}

func (s *Service) thread(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	a := struct {
		Channel, TS, Cursor string
		Limit               int
	}{Limit: 100}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	if a.TS == "" {
		return nil, errors.New("ts required")
	}
	return s.messages(ctx, channel, "conversations.replies", pageQuery(url.Values{"channel": {channel}, "ts": {a.TS}}, a.Limit, a.Cursor))
}

func (s *Service) history(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	a := struct {
		Channel, Oldest, Latest, Cursor string
		Limit                           int
	}{Limit: 50}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	q := pageQuery(url.Values{"channel": {channel}}, a.Limit, a.Cursor)
	if a.Oldest != "" {
		q.Set("oldest", a.Oldest)
	}
	if a.Latest != "" {
		q.Set("latest", a.Latest)
	}
	return s.messages(ctx, channel, "conversations.history", q)
}

func (s *Service) channels(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	a := struct {
		Query      string
		MemberOnly *bool `json:"member_only"`
		Types      string
		Limit      int
	}{Types: "public,private", Limit: 200}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	var types []string
	for _, t := range strings.Split(a.Types, ",") {
		switch t = strings.TrimSpace(t); t {
		case "public", "private":
			types = append(types, t+"_channel")
		default:
			return nil, fmt.Errorf("unknown channel type %q (use public, private)", t)
		}
	}
	memberOnly := a.MemberOnly == nil || *a.MemberOnly
	method := "conversations.list"
	if memberOnly {
		method = "users.conversations"
	}
	query := strings.ToLower(strings.TrimPrefix(a.Query, "#"))
	type channelInfo struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		IsPrivate  bool   `json:"is_private"`
		IsMember   bool   `json:"is_member"`
		Topic      string `json:"topic,omitempty"`
		Purpose    string `json:"purpose,omitempty"`
		NumMembers int    `json:"num_members,omitempty"`
	}
	b := budget{}
	list := []channelInfo{}
	cursor := ""
	for {
		out, err := s.slackCall(ctx, method, pageQuery(url.Values{"types": {strings.Join(types, ",")}, "exclude_archived": {"true"}}, 200, cursor))
		if err != nil {
			return nil, err
		}
		for _, c := range field[[]rawChannel](out, "channels") {
			if query != "" && !strings.Contains(strings.ToLower(c.Name), query) {
				continue
			}
			info := channelInfo{ID: c.ID, Name: c.Name, IsPrivate: c.IsPrivate, IsMember: c.IsMember || memberOnly, Topic: clipBytes(c.Topic.Value, textBytes), Purpose: clipBytes(c.Purpose.Value, textBytes), NumMembers: c.NumMembers}
			if len(list) >= a.Limit || !b.fits(info) {
				return map[string]any{"channels": list, "truncated": true}, nil
			}
			list = append(list, info)
		}
		if cursor = nextCursor(out); cursor == "" {
			return map[string]any{"channels": list, "truncated": false}, nil
		}
	}
}

type rawUser struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	RealName string `json:"real_name"`
	IsBot    bool   `json:"is_bot"`
	Deleted  bool   `json:"deleted"`
	IsAdmin  bool   `json:"is_admin"`
	TZ       string `json:"tz"`
	TZLabel  string `json:"tz_label"`
	TZOffset int    `json:"tz_offset"`
	Profile  struct {
		DisplayName string `json:"display_name"`
		RealName    string `json:"real_name"`
		Title       string `json:"title"`
	} `json:"profile"`
}

type userInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	RealName    string `json:"real_name,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	IsBot       bool   `json:"is_bot"`
	Deleted     bool   `json:"deleted"`
}

func (u rawUser) info() userInfo {
	realName := u.RealName
	if realName == "" {
		realName = u.Profile.RealName
	}
	return userInfo{ID: u.ID, Name: u.Name, RealName: realName, DisplayName: u.Profile.DisplayName, IsBot: u.IsBot, Deleted: u.Deleted}
}

type directory struct {
	at    time.Time
	users []userInfo
}

func (s *Service) directory(ctx context.Context) ([]userInfo, error) {
	s.namesMu.Lock()
	d := s.userDirectory
	s.namesMu.Unlock()
	if d.users != nil && time.Since(d.at) < directoryTTL {
		return d.users, nil
	}
	var users []userInfo
	cursor := ""
	for {
		out, err := s.slackCall(ctx, "users.list", pageQuery(url.Values{}, directoryLimit, cursor))
		if err != nil {
			return nil, err
		}
		for _, u := range field[[]rawUser](out, "members") {
			users = append(users, u.info())
		}
		if cursor = nextCursor(out); cursor == "" {
			break
		}
	}
	s.namesMu.Lock()
	s.userDirectory = directory{at: time.Now(), users: users}
	s.namesMu.Unlock()
	return users, nil
}

func (s *Service) members(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Channel string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	var ids []string
	cursor := ""
	for len(ids) < maxMembers {
		out, err := s.slackCall(ctx, "conversations.members", pageQuery(url.Values{"channel": {channel}}, 200, cursor))
		if err != nil {
			return nil, err
		}
		ids = append(ids, field[[]string](out, "members")...)
		if cursor = nextCursor(out); cursor == "" {
			break
		}
	}
	users, err := s.directory(ctx)
	if err != nil {
		return nil, err
	}
	byID := map[string]userInfo{}
	for _, u := range users {
		byID[u.ID] = u
	}
	type member struct {
		ID       string `json:"id"`
		Name     string `json:"name,omitempty"`
		RealName string `json:"real_name,omitempty"`
		IsBot    bool   `json:"is_bot"`
	}
	b := budget{}
	list := []member{}
	for _, id := range ids {
		u := byID[id]
		m := member{ID: id, Name: u.Name, RealName: u.RealName, IsBot: u.IsBot}
		if !b.fits(m) {
			break
		}
		list = append(list, m)
	}
	return map[string]any{"channel": channel, "members": list, "truncated": b.truncated || cursor != ""}, nil
}

func (s *Service) users(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Query string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	users, err := s.directory(ctx)
	if err != nil {
		return nil, err
	}
	query := strings.ToLower(strings.TrimPrefix(a.Query, "@"))
	b := budget{}
	list := []userInfo{}
	for _, u := range users {
		if query != "" && !strings.Contains(strings.ToLower(u.Name+"\n"+u.RealName+"\n"+u.DisplayName), query) {
			continue
		}
		if !b.fits(u) {
			break
		}
		list = append(list, u)
	}
	return map[string]any{"users": list, "truncated": b.truncated}, nil
}

func (s *Service) user(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ User string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if a.User == "" {
		return nil, errors.New("user required")
	}
	out, err := s.slackCall(ctx, "users.info", url.Values{"user": {a.User}})
	if err != nil {
		return nil, err
	}
	u := field[rawUser](out, "user")
	i := u.info()
	return map[string]any{"id": i.ID, "name": i.Name, "real_name": i.RealName, "display_name": i.DisplayName, "title": clipBytes(u.Profile.Title, textBytes), "is_bot": i.IsBot, "is_admin": u.IsAdmin, "deleted": i.Deleted, "tz": u.TZ, "tz_label": u.TZLabel, "tz_offset": u.TZOffset}, nil
}

func (s *Service) permalink(ctx context.Context, channel, ts string) (string, error) {
	out, err := s.slackCall(ctx, "chat.getPermalink", url.Values{"channel": {channel}, "message_ts": {ts}})
	if err != nil {
		return "", err
	}
	return field[string](out, "permalink"), nil
}

func (s *Service) permalinkCall(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Channel, TS string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	link, err := s.permalink(ctx, channel, a.TS)
	if err != nil {
		return nil, err
	}
	return map[string]any{"channel": channel, "ts": a.TS, "permalink": link}, nil
}

func (s *Service) post(ctx context.Context, conversation string, args json.RawMessage) (any, error) {
	var a struct {
		Channel, Text string
		ThreadTS      string `json:"thread_ts"`
		Broadcast     bool
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("text required")
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	dm := strings.HasPrefix(channel, "D")
	thread := a.ThreadTS
	if dm {
		thread = "" // api() never threads DM deliveries
	}
	// Every posted part is bound at once, so owner replies under any visible part wake this
	// conversation even if a later part fails. Channel continuations go under the first part.
	var posted []string
	for i, part := range SplitMarkdown(a.Text) {
		payload := map[string]any{"channel": channel, "markdown_text": part, "unfurl_links": false, "unfurl_media": false}
		if thread != "" {
			payload["thread_ts"] = thread
			if a.Broadcast && i == 0 {
				payload["reply_broadcast"] = true
			}
		}
		out, err := s.slackCall(ctx, "chat.postMessage", payload)
		if err != nil {
			if len(posted) > 0 {
				return nil, fmt.Errorf("posted parts %s in %s, then %w", strings.Join(posted, ","), channel, err)
			}
			return nil, err
		}
		ts := field[string](out, "ts")
		posted = append(posted, ts)
		if err := s.BindPostedRoute(ctx, conversation, channel, thread, ts); err != nil {
			return nil, fmt.Errorf("posted parts %s in %s, but binding reply routing failed: %v", strings.Join(posted, ","), channel, err)
		}
		if thread == "" && !dm {
			thread = ts
		}
	}
	ts := posted[0]
	result := map[string]any{"channel": channel, "ts": ts, "thread": ts}
	if thread != "" {
		result["thread"] = thread
	}
	if len(posted) > 1 {
		result["parts"] = posted
	}
	if link, err := s.permalink(ctx, channel, ts); err != nil {
		result["permalink_error"] = err.Error()
	} else {
		result["permalink"] = link
	}
	return result, nil
}

func (s *Service) edit(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Channel, TS, Text string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	if strings.TrimSpace(a.Text) == "" {
		return nil, errors.New("text required")
	}
	if len(SplitMarkdown(a.Text)) > 1 {
		return nil, errors.New("text does not fit one Slack message (11,000 characters)")
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "chat.update", map[string]any{"channel": channel, "ts": a.TS, "markdown_text": a.Text}); err != nil {
		return nil, err
	}
	return map[string]any{"channel": channel, "ts": a.TS, "edited": true}, nil
}

func (s *Service) deleteMessage(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct{ Channel, TS string }
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	if _, err := s.slackCall(ctx, "chat.delete", map[string]any{"channel": channel, "ts": a.TS}); err != nil {
		return nil, err
	}
	return map[string]any{"channel": channel, "ts": a.TS, "deleted": true}, nil
}

func (s *Service) react(ctx context.Context, _ string, args json.RawMessage) (any, error) {
	var a struct {
		Channel, TS, Emoji string
		Remove             bool
	}
	if err := decodeArgs(args, &a); err != nil {
		return nil, err
	}
	name := strings.Trim(a.Emoji, ":")
	if name == "" {
		return nil, errors.New("emoji required")
	}
	channel, err := s.resolveChannel(ctx, a.Channel)
	if err != nil {
		return nil, err
	}
	method := "reactions.add"
	if a.Remove {
		method = "reactions.remove"
	}
	if _, err := s.slackCall(ctx, method, map[string]any{"channel": channel, "timestamp": a.TS, "name": name}); err != nil {
		return nil, err
	}
	return map[string]any{"channel": channel, "ts": a.TS, "emoji": name, "removed": a.Remove}, nil
}

// shareTargets resolves the either-or channels/users arguments of the access.set methods.
func (s *Service) shareTargets(ctx context.Context, payload map[string]any, access string, channels, users []string) error {
	if access != "read" && access != "write" {
		return errors.New("access must be read or write")
	}
	payload["access_level"] = access
	switch {
	case len(channels) > 0 && len(users) > 0:
		return errors.New("pass channels or users, not both")
	case len(channels) > 0:
		ids := make([]string, len(channels))
		for i, c := range channels {
			id, err := s.resolveChannel(ctx, c)
			if err != nil {
				return err
			}
			ids[i] = id
		}
		payload["channel_ids"] = ids
	case len(users) > 0:
		payload["user_ids"] = users
	default:
		return errors.New("channels or users required")
	}
	return nil
}
