package apiserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nickspopov/stead/internal/engine"
	"github.com/nickspopov/stead/internal/localapi"
)

// EventSource is one running profile's event hub; Instance changes on every start.
type EventSource struct {
	ProfileID, Instance string
	Hub                 *engine.Hub
}

// The merged stream's cursor: hostCursorPrefix + base64url(JSON {profile: "instance:seq"}).
const hostCursorPrefix = "h1."

func encodeHostCursor(positions map[string]string) string {
	data, _ := json.Marshal(positions)
	return hostCursorPrefix + base64.RawURLEncoding.EncodeToString(data)
}

func decodeHostCursor(cursor string) (map[string]string, bool) {
	raw, ok := strings.CutPrefix(cursor, hostCursorPrefix)
	if !ok {
		return nil, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	var positions map[string]string
	if err != nil || json.Unmarshal(data, &positions) != nil || positions == nil {
		return nil, false
	}
	return positions, true
}

// hostEvents is the merged GET /v1/events of a host: every running profile's
// events with their profile_id, profile.changed after lifecycle changes, and
// a composite cursor. A resync with a profile_id asks to refetch that profile
// and the stream goes on; a resync without one ends the stream.
func hostEvents(config HostConfig, w http.ResponseWriter, r *http.Request) error {
	query := r.URL.Query()
	only, conversation := query.Get("profile"), query.Get("conversation_id")
	var resume map[string]string
	if after := query.Get("after"); after != "" {
		var ok bool
		if resume, ok = decodeHostCursor(after); !ok && !strings.Contains(after, ":") {
			return invalid("after must be a cursor from this event stream")
		}
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	controller := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	stream := &hostStream{w: w, controller: controller, ctx: ctx, only: only, positions: map[string]string{}, subs: map[string]*hostSub{}, items: make(chan hostItem)}
	defer stream.closeAll()
	if query.Get("after") != "" && resume == nil {
		// An old single-home cursor "<instance>:<seq>": its positions are unknown here.
		return stream.resync("", "restart")
	}
	changed := config.Changed()
	views := profileViews(config.Profiles())
	var resyncs []string
	for _, source := range config.Sources() {
		if only != "" && source.ProfileID != only {
			continue
		}
		if reason := stream.subscribe(source, resume); reason != "" {
			resyncs = append(resyncs, source.ProfileID, reason)
		}
	}
	if stream.flush(": connected\n\n") != nil {
		return nil
	}
	for i := 0; i < len(resyncs); i += 2 {
		if stream.resync(resyncs[i], resyncs[i+1]) != nil {
			return nil
		}
	}
	ticker := time.NewTicker(keepalive)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if stream.flush(": keepalive\n\n") != nil {
				return nil
			}
		case <-changed:
			changed = config.Changed()
			next := profileViews(config.Profiles())
			if stream.profilesChanged(views, next) != nil {
				return nil
			}
			views = next
			if stream.sourcesChanged(config.Sources()) != nil {
				return nil
			}
		case item := <-stream.items:
			if stream.subs[item.profile] != item.sub {
				continue // a subscription replaced after a restart
			}
			if item.closed {
				if item.sub.sub.Overflowed() {
					return stream.resync("", "slow_reader")
				}
				delete(stream.subs, item.profile)
				continue
			}
			stream.positions[item.profile] = item.sub.instance + ":" + strconv.FormatUint(item.event.Seq, 10)
			if conversation != "" && item.event.ConversationID != conversation && item.event.ConversationID != "" {
				continue
			}
			frame, err := eventFrame(item.event, item.profile, encodeHostCursor(stream.positions))
			if err != nil {
				return err
			}
			if stream.flush(frame) != nil {
				return nil
			}
		}
	}
}

type hostStream struct {
	w          http.ResponseWriter
	controller *http.ResponseController
	ctx        context.Context
	only       string
	positions  map[string]string // profile -> "instance:seq" delivered so far
	subs       map[string]*hostSub
	items      chan hostItem
}

type hostSub struct {
	instance string
	sub      *engine.Subscription
}

type hostItem struct {
	profile string
	sub     *hostSub
	event   engine.Event
	closed  bool
}

// subscribe follows source from the resume position when it is still
// covered and returns a resync reason otherwise ("" = none needed).
func (s *hostStream) subscribe(source EventSource, resume map[string]string) string {
	reason := ""
	after := source.Hub.Seq()
	if resume != nil {
		instance, seq, _ := strings.Cut(resume[source.ProfileID], ":")
		n, err := strconv.ParseUint(seq, 10, 64)
		if instance == source.Instance && err == nil {
			after = n
		} else {
			reason = "restart"
		}
	}
	sub, ok := source.Hub.Subscribe(after, subscriberEvents)
	if !ok {
		reason = "gap"
		after = source.Hub.Seq()
		sub, _ = source.Hub.Subscribe(after, subscriberEvents)
	}
	if sub == nil {
		return reason
	}
	if old := s.subs[source.ProfileID]; old != nil {
		old.sub.Close()
	}
	current := &hostSub{instance: source.Instance, sub: sub}
	s.subs[source.ProfileID] = current
	s.positions[source.ProfileID] = source.Instance + ":" + strconv.FormatUint(after, 10)
	go func() {
		for event := range sub.Events() {
			select {
			case s.items <- hostItem{profile: source.ProfileID, sub: current, event: event}:
			case <-s.ctx.Done():
				return
			}
		}
		select {
		case s.items <- hostItem{profile: source.ProfileID, sub: current, closed: true}:
		case <-s.ctx.Done():
		}
	}()
	return reason
}

func (s *hostStream) closeAll() {
	for _, sub := range s.subs {
		sub.sub.Close()
	}
}

// sourcesChanged follows started or restarted profiles from their current
// position (with a profile resync) and drops stopped ones.
func (s *hostStream) sourcesChanged(sources []EventSource) error {
	running := map[string]bool{}
	for _, source := range sources {
		if s.only != "" && source.ProfileID != s.only {
			continue
		}
		running[source.ProfileID] = true
		if current := s.subs[source.ProfileID]; current != nil && current.instance == source.Instance {
			continue
		}
		s.subscribe(source, nil)
		if err := s.resync(source.ProfileID, "restart"); err != nil {
			return err
		}
	}
	for id, sub := range s.subs {
		if !running[id] {
			sub.sub.Close()
			delete(s.subs, id)
			delete(s.positions, id)
		}
	}
	return nil
}

func profileViews(list []localapi.Profile) map[string]localapi.Profile {
	views := make(map[string]localapi.Profile, len(list))
	for _, p := range list {
		views[p.ID] = p
	}
	return views
}

// profilesChanged emits profile.changed for every new, changed or archived profile.
func (s *hostStream) profilesChanged(before, after map[string]localapi.Profile) error {
	for id, p := range after {
		if old, ok := before[id]; ok && sameProfile(old, p) {
			continue
		}
		if err := s.profileEvent(p); err != nil {
			return err
		}
	}
	for id, p := range before {
		if _, ok := after[id]; !ok {
			if err := s.profileEvent(localapi.Profile{ID: id, Name: p.Name, State: localapi.ProfileArchived}); err != nil {
				return err
			}
		}
	}
	return nil
}

func sameProfile(a, b localapi.Profile) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func (s *hostStream) profileEvent(p localapi.Profile) error {
	if s.only != "" && p.ID != s.only {
		return nil
	}
	payload, _ := json.Marshal(p)
	return s.event(localapi.Event{ProfileID: p.ID, Kind: localapi.EventProfileChanged, Payload: payload})
}

// resync with a profile asks to refetch it; without one it ends the stream.
func (s *hostStream) resync(profile, reason string) error {
	payload, _ := json.Marshal(localapi.ResyncPayload{Reason: reason})
	return s.event(localapi.Event{ProfileID: profile, Kind: localapi.EventResync, Payload: payload})
}

func (s *hostStream) event(event localapi.Event) error {
	frame := ""
	if event.ProfileID != "" {
		event.Cursor = encodeHostCursor(s.positions)
		frame = "id: " + event.Cursor + "\n"
	}
	data, _ := json.Marshal(event)
	return s.flush(frame + "data: " + string(data) + "\n\n")
}

func (s *hostStream) flush(frame string) error {
	s.controller.SetWriteDeadline(time.Now().Add(writeTimeout))
	if _, err := s.w.Write([]byte(frame)); err != nil {
		return err
	}
	return s.controller.Flush()
}
