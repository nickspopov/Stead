package apiserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/nickspopov/stead/internal/localapi"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nickspopov/stead/internal/emoji"
	"github.com/nickspopov/stead/internal/hostres"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/kernel"
	"github.com/nickspopov/stead/internal/provider"
	"github.com/nickspopov/stead/internal/sessions"
	"github.com/nickspopov/stead/internal/store"
)

// interruptedResult is the host repair text written by Engine.reconcileTools.
const interruptedResult = "Execution was interrupted before a durable result."

func bounded(text string, bytes int, max int) localapi.BoundedText {
	if len(text) > max {
		cut := max
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut]
	}
	return localapi.BoundedText{Text: text, Bytes: bytes, Truncated: len(text) < bytes}
}

// tail keeps the last part of text, for shell output.
func tail(text string, max int) localapi.BoundedText {
	size := len(text)
	if size > max {
		cut := size - max
		for cut < size && !utf8.RuneStart(text[cut]) {
			cut++
		}
		text = text[cut:]
	}
	return localapi.BoundedText{Text: text, Bytes: size, Truncated: len(text) < size}
}

func clipped(c store.Clipped, max int) *localapi.BoundedText {
	if c.Bytes == 0 {
		return nil
	}
	b := bounded(c.Text, c.Bytes, max)
	return &b
}

func boundedPtr(text string, max int) *localapi.BoundedText {
	if text == "" {
		return nil
	}
	b := bounded(text, len(text), max)
	return &b
}

func intParam(r *http.Request, name string, fallback, min, max int) (int, error) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		return 0, invalid("%s must be an integer %d..%d", name, min, max)
	}
	return n, nil
}

func nsTime(ns int64) *time.Time {
	if ns <= 0 {
		return nil
	}
	t := time.Unix(0, ns).UTC()
	return &t
}

func notFound(what string) *HTTPError {
	return apiError(http.StatusNotFound, localapi.CodeNotFound, what+" not found")
}

// conversationView validates the path conversation and returns its summary.
func (s *server) conversationView(ctx context.Context, id string) (store.ConversationView, error) {
	view, err := s.Engine.Store.ConversationView(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return view, notFound("conversation")
	}
	return view, err
}

// writable validates the path conversation of a mutation; imported history
// admits none.
func (s *server) writable(ctx context.Context, id string) error {
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	if store.IsArchive(id) {
		return apiError(http.StatusForbidden, localapi.CodeReadOnly, "imported history is read-only")
	}
	return nil
}

func (s *server) info(w http.ResponseWriter, r *http.Request) error {
	defaultProvider, defaultModel, defaultThinking := s.Engine.DefaultModel()
	info := localapi.Info{
		ProtocolVersion: localapi.ProtocolVersion, DaemonInstance: s.Instance, PID: os.Getpid(), State: "running", Home: s.home,
		Product: "Stead", DefaultModel: localapi.ModelSelection{Provider: defaultProvider, Model: defaultModel, Thinking: defaultThinking},
		SlackEnabled: s.SlackEnabled, Limits: limits,
		Capabilities: []string{localapi.CommandConversationCreate, localapi.CommandInputSubmit, localapi.CommandConversationStop, localapi.CommandModelSet, localapi.CommandModelSetDefault, localapi.CommandChannelDeliver,
			"conversations", "snapshot", "history", "commands.receipt", "work", "jobs", "shells", "shell.tail", "kernel", "timings", "memory", "model", "models", "events.snapshot_resync", "profiles", "context.compact", "content", "runtime", "skills", "mcp", "mcp.switch", "context", "usage", "history.after", "attachments.read",
			"agent.cancel", "queue.cancel", "queue.items", "profile.work", "profile.shells", "attachments", "job.pause", "job.resume", "job.cancel", "conversation.rename", "conversation.background", "conversation.pin", "jobs.occurrences", "search", "memory.search", "artifacts", "host.resources", "board", "board.pin", "settled", "conversations.archive", "resident.chat", "resident.manage", "resident.inspection", "input.reply_to", "reminders", "goal", localapi.CommandNativeToolsSet, localapi.CapabilityOwnerInstructions},
	}
	if s.State != nil {
		info.State = s.State()
	}
	if s.Engine.Memory != nil {
		if snapshot, err := s.Engine.Memory.Snapshot(r.Context()); err == nil {
			info.MemoryRevision = snapshot.Revision
		}
	}
	return writeJSON(w, http.StatusOK, info)
}

// slowHostSample is the sample duration above which the daemon logs it.
const slowHostSample = 500 * time.Millisecond

// hostResources answers from a sample cached for hostres.CacheFor.
func (s *server) hostResources(w http.ResponseWriter, r *http.Request) error {
	result, took := s.host.Sample(r.Context(), s.hostRegistry)
	if took > slowHostSample {
		fmt.Fprintf(os.Stderr, "local API: host sample took %v\n", took)
	}
	return writeJSON(w, http.StatusOK, result)
}

func (s *server) hostRegistry(ctx context.Context) (hostres.Registry, error) {
	reg := hostres.Registry{DaemonPID: os.Getpid()}
	var ok bool
	reg.Kernels, ok = s.Engine.KernelPIDs()
	reg.KernelsUnknown = !ok
	owners := make([]string, 0, len(reg.Kernels))
	for _, id := range reg.Kernels {
		owners = append(owners, id)
	}
	if s.Engine.Processes != nil {
		handles, err := s.Engine.Processes.ListRunning(ctx, limits.MaxWorkAgents)
		if err != nil {
			return reg, err
		}
		for _, h := range handles {
			if h.PID > 0 {
				reg.Shells = append(reg.Shells, hostres.Shell{PID: h.PID, ID: h.ID, ConversationID: h.OwnerID, Command: h.Command})
				owners = append(owners, h.OwnerID)
			}
		}
	}
	reg.Titles = s.ownerTitles(ctx, owners)
	return reg, nil
}

// hostTitleTTL bounds how long a renamed owner keeps its old title in samples.
const hostTitleTTL = 30 * time.Second

// ownerTitles names the owners of kernels and shells as the conversation list
// does. A title is computed once per owner and kept while the owner has live
// processes, renewed after hostTitleTTL; an unreadable owner stays unnamed.
func (s *server) ownerTitles(ctx context.Context, owners []string) map[string]string {
	now := time.Now()
	cache := map[string]hostTitle{}
	var catalog map[string]sessions.Session
	for _, id := range owners {
		if _, done := cache[id]; done || id == "" {
			continue
		}
		if cached, ok := s.hostTitles[id]; ok && now.Sub(cached.at) < hostTitleTTL {
			cache[id] = cached
			continue
		}
		if catalog == nil {
			var err error
			if catalog, err = s.catalog(ctx); err != nil {
				fmt.Fprintf(os.Stderr, "local API: host sample titles: %v\n", err)
			}
		}
		entry := hostTitle{at: now}
		if view, err := s.Engine.Store.ConversationView(ctx, id); err == nil {
			if origin, err := s.origin(ctx, id); err == nil {
				entry.title = s.project(ctx, view, origin, catalog).Title
			}
		}
		cache[id] = entry
	}
	s.hostTitles = cache
	titles := make(map[string]string, len(cache))
	for id, entry := range cache {
		titles[id] = entry.title
	}
	return titles
}

// profiles lists the one profile this daemon serves.
func (s *server) profiles(w http.ResponseWriter, r *http.Request) error {
	provider, model, _ := s.Engine.DefaultModel()
	profile := localapi.Profile{ID: s.ProfileID, Name: "Stead", Mode: localapi.ModeHarness, Model: provider + "/" + model}
	if s.State != nil {
		profile.State = s.State()
	}
	data, err := os.ReadFile(filepath.Join(s.home, "config.json"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err == nil {
		var config struct {
			Name string `json:"name"`
		}
		if err = json.Unmarshal(data, &config); err != nil {
			return err
		}
		if config.Name != "" {
			profile.Name = config.Name
		}
	}
	return writeJSON(w, http.StatusOK, localapi.ProfileList{Profiles: []localapi.Profile{profile}})
}

// catalog indexes managed root sessions by ID; deleted roots are excluded by callers.
func (s *server) catalog(ctx context.Context) (map[string]sessions.Session, error) {
	out := map[string]sessions.Session{}
	if s.Engine.Sessions == nil {
		return out, nil
	}
	items, err := s.Engine.Sessions.List(ctx, true)
	for _, item := range items {
		out[item.ID] = item
	}
	return out, err
}

func (s *server) project(ctx context.Context, view store.ConversationView, origin string, catalog map[string]sessions.Session) localapi.Conversation {
	if origin == localapi.OriginArchive {
		c := localapi.Conversation{ID: view.ID, Title: titleFrom(view.Title), Origin: origin, LastActivityAt: nsTime(view.LastMessageNS)}
		if c.Title == "" {
			c.Title = titleFrom(view.FirstUserText)
		}
		return c
	}
	c := localapi.Conversation{ID: view.ID, Origin: origin, Writable: origin != localapi.OriginChild, Background: view.Background, BackgroundSince: nsTime(view.BackgroundSinceNS), BackgroundClearedAt: nsTime(view.BackgroundClearedNS), Pinned: view.PinOrder}
	if item, ok := catalog[view.ID]; ok {
		c.Name, c.CWD = item.Name, item.CWD
	}
	if origin == localapi.OriginChild && s.Engine.Tasks != nil {
		if parent, isChild, err := s.Engine.Tasks.Parent(ctx, view.ID); err == nil && isChild {
			c.ParentID = parent
			if agents, err := s.Engine.Tasks.Collect(ctx, parent); err == nil {
				for _, agent := range agents {
					if agent.ID == view.ID {
						c.Name = agent.Name
					}
				}
			}
		}
	}
	c.Title = c.Name
	if c.Title == "" {
		c.Title = titleFrom(view.FirstUserText)
	}
	if c.Title == "" && len(view.ID) >= 8 {
		c.Title = view.ID[:8]
	}
	if config, err := s.Engine.ConversationConfig(ctx, view.ID); err == nil {
		c.Model = localapi.ModelSelection{Provider: config.Provider, Model: config.Model, Thinking: config.Thinking}
		c.NativeTools = config.NativeTools
	}
	if state, err := s.Engine.Store.Resident(ctx, view.ID); err == nil {
		c.Writable = state.Mode == store.ResidentOn
		c.Resident = &localapi.ConversationResident{Mode: state.Mode, Epoch: state.Epoch}
		if final, seq, err := s.Engine.Store.ResidentLocalReply(ctx, view.ID); err == nil {
			c.Resident.LocalReply = localapi.ReplyMark{MessageID: final, ActionSeq: seq}
		}
	}
	if view.RunID != "" {
		c.LastRun = &localapi.RunState{ID: view.RunID, Status: view.RunStatus, StartedAt: nsTime(view.RunStartedNS), FinishedAt: nsTime(view.RunFinishedNS)}
		c.Active = view.RunStatus == "running"
		c.LastRun.ModelDelayed = c.Active && s.Engine.ModelDelayed(view.RunID)
		c.LastActivityAt = nsTime(max(view.RunStartedNS, view.RunFinishedNS))
	}
	return c
}

func titleFrom(text string) string {
	text, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
	text = strings.TrimSpace(text)
	if utf8.RuneCountInString(text) > 80 {
		runes := []rune(text)
		text = string(runes[:79]) + "…"
	}
	return text
}

func (s *server) conversations(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	filter := r.URL.Query().Get("origin")
	switch filter {
	case "", localapi.OriginLocal, localapi.OriginSlack, localapi.OriginChild, localapi.OriginArchive:
	default:
		return invalid("origin must be local, slack, child or archive")
	}
	limit, err := intParam(r, "limit", limits.MaxPageRows, 1, limits.MaxPageRows)
	if err != nil {
		return err
	}
	offset := 0
	if cursor := r.URL.Query().Get("cursor"); cursor != "" {
		raw, decodeErr := base64.RawURLEncoding.DecodeString(cursor)
		n, convErr := strconv.Atoi(strings.TrimPrefix(string(raw), "o:"))
		if decodeErr != nil || convErr != nil || n < 0 || !strings.HasPrefix(string(raw), "o:") {
			return invalid("invalid cursor")
		}
		offset = n
	}
	if filter == localapi.OriginArchive {
		return s.archives(w, r, offset, limit)
	}
	views, err := s.Engine.Store.ConversationViews(ctx)
	if err != nil {
		return err
	}
	catalog, err := s.catalog(ctx)
	if err != nil {
		return err
	}
	type match struct {
		view   store.ConversationView
		origin string
	}
	var matches []match
	for _, view := range views {
		if item, ok := catalog[view.ID]; ok && item.Status != "active" && item.Status != "" {
			continue
		}
		origin, err := s.origin(ctx, view.ID)
		if err != nil {
			return err
		}
		if filter == origin || filter == "" && origin != localapi.OriginChild {
			matches = append(matches, match{view, origin})
		}
	}
	list := localapi.ConversationList{Conversations: []localapi.Conversation{}}
	for i := offset; i < len(matches) && i < offset+limit; i++ {
		c := s.project(ctx, matches[i].view, matches[i].origin, catalog)
		if s.Engine.Tasks != nil {
			if c.Queued, _, err = s.Host.QueueCounts(ctx, c.ID); err != nil {
				return err
			}
		}
		list.Conversations = append(list.Conversations, c)
	}
	listed := make([]*localapi.Conversation, len(list.Conversations))
	for i := range list.Conversations {
		listed[i] = &list.Conversations[i]
	}
	if err = s.withReminders(ctx, "", listed...); err != nil {
		return err
	}
	if err = s.withListedGoals(ctx, listed...); err != nil {
		return err
	}
	if err = s.withAttention(ctx, "", listed...); err != nil {
		return err
	}
	if offset+limit < len(matches) {
		list.NextCursor = base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset+limit)))
	}
	return writeJSON(w, http.StatusOK, list)
}

// archives pages imported history; archives have no runs, queue or session.
func (s *server) archives(w http.ResponseWriter, r *http.Request, offset, limit int) error {
	views, err := s.Engine.Store.ArchiveViews(r.Context(), offset, limit+1)
	if err != nil {
		return err
	}
	list := localapi.ConversationList{Conversations: []localapi.Conversation{}}
	for i, view := range views {
		if i == limit {
			list.NextCursor = base64.RawURLEncoding.EncodeToString([]byte("o:" + strconv.Itoa(offset+limit)))
			break
		}
		list.Conversations = append(list.Conversations, s.project(r.Context(), view, localapi.OriginArchive, nil))
	}
	return writeJSON(w, http.StatusOK, list)
}

// maxStepExtension bounds how far a page grows to keep a step whole.
const maxStepExtension = 64

// olderPage reads messages before a message id (0 = newest) and never splits a
// call from its result within the bounded extension.
func (s *server) olderPage(ctx context.Context, conv string, before int64, limit int) ([]store.MessageView, bool, error) {
	messages, more, err := s.Engine.Store.MessagePage(ctx, conv, before, limit, limits.MaxCodeBytes)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, notFound("conversation")
	}
	if err != nil {
		return nil, false, err
	}
	for extended := 0; more && extended < maxStepExtension && orphanResult(messages); extended += 8 {
		var older []store.MessageView
		older, more, err = s.Engine.Store.MessagePage(ctx, conv, messages[0].ID, 8, limits.MaxCodeBytes)
		if err != nil {
			return nil, false, err
		}
		// Stop at the first message that completes the page, so the
		// extension does not pull in the next older step.
		for i := len(older) - 1; i >= 0; i-- {
			messages = append([]store.MessageView{older[i]}, messages...)
			if !orphanResult(messages) {
				more = more || i > 0
				break
			}
		}
	}
	return messages, more, nil
}

// newerPage reads messages after a message id; it grows forward while a call
// in the page waits for a result that is already stored.
func (s *server) newerPage(ctx context.Context, conv string, after int64, limit int) ([]store.MessageView, bool, error) {
	messages, more, err := s.Engine.Store.MessagesAfter(ctx, conv, after, limit, limits.MaxCodeBytes)
	if errors.Is(err, store.ErrNotFound) {
		return nil, false, notFound("conversation")
	}
	if err != nil {
		return nil, false, err
	}
	for extended := 0; more && extended < maxStepExtension && openCall(messages); extended += 8 {
		var newer []store.MessageView
		newer, more, err = s.Engine.Store.MessagesAfter(ctx, conv, messages[len(messages)-1].ID, 8, limits.MaxCodeBytes)
		if err != nil {
			return nil, false, err
		}
		for i, m := range newer {
			messages = append(messages, m)
			if !openCall(messages) {
				more = more || i < len(newer)-1
				break
			}
		}
	}
	return messages, more, nil
}

func orphanResult(messages []store.MessageView) bool {
	calls := map[string]bool{}
	for _, m := range messages {
		if m.Role == "assistant" && m.ToolCallID != "" {
			calls[m.ToolCallID] = true
		}
		if m.Role == "tool" && !calls[m.ToolCallID] {
			return true
		}
	}
	return false
}

func openCall(messages []store.MessageView) bool {
	open := map[string]bool{}
	for _, m := range messages {
		if m.Role == "assistant" && m.ToolCallID != "" {
			open[m.ToolCallID] = true
		}
		if m.Role == "tool" {
			delete(open, m.ToolCallID)
		}
	}
	return len(open) > 0
}

// transcript maps messages to rows and summarizes the runs they reference.
func (s *server) transcript(ctx context.Context, conv string, messages []store.MessageView) ([]localapi.Row, []localapi.RunState, error) {
	if store.IsArchive(conv) {
		for i := range messages {
			text := &messages[i].Text
			body := store.ArchiveBody(text.Text)
			text.Bytes -= len(text.Text) - len(body)
			text.Text = body
		}
	}
	out := rows(messages)
	if err := s.linkArtifacts(ctx, conv, out); err != nil {
		return nil, nil, err
	}
	if err := s.linkQuotes(ctx, conv, out); err != nil {
		return nil, nil, err
	}
	var ids []string
	seen := map[string]bool{}
	for _, row := range out {
		if row.RunID != "" && !seen[row.RunID] {
			seen[row.RunID] = true
			ids = append(ids, row.RunID)
		}
	}
	summaries, err := s.Engine.Store.RunSummaries(ctx, conv, ids)
	if err != nil {
		return nil, nil, err
	}
	runs := []localapi.RunState{}
	for _, run := range summaries {
		state := localapi.RunState{FinalMessageID: run.FinalMessageID, ID: run.ID, Status: run.Status, StartedAt: nsTime(run.StartedNS), FinishedAt: nsTime(run.FinishedNS), Failure: run.Failure, FailedModel: run.Model}
		if run.Status == "running" {
			state.FinishedAt = nil
		}
		runs = append(runs, state)
	}
	return out, runs, nil
}

// linkQuotes fills Row.Quote for the owner rows of an ordinary conversation
// that reply to an agent message (Source.ReplyTo), also when the message is
// outside the page.
func (s *server) linkQuotes(ctx context.Context, conv string, rows []localapi.Row) error {
	var keys []string
	for _, r := range rows {
		if r.Kind == localapi.RowUser && r.Source != nil && r.Source.Kind == "owner" && r.Source.ReplyTo != "" {
			keys = append(keys, r.Source.ReplyTo)
		}
	}
	quotes, err := s.Engine.Store.ReplyQuotes(ctx, conv, keys)
	if err != nil {
		return err
	}
	for i := range rows {
		if r := &rows[i]; r.Kind == localapi.RowUser && r.Source != nil && r.Source.Kind == "owner" {
			if q, ok := quotes[r.Source.ReplyTo]; ok {
				r.Quote = &localapi.ChatQuote{Key: q.Key, Author: q.Author, Text: q.Text, Missing: q.Missing}
			}
		}
	}
	return nil
}

// rows maps history to safe transcript rows (contract §6).
func rows(messages []store.MessageView) []localapi.Row {
	out := []localapi.Row{}
	steps := map[string]*localapi.Step{}
	for _, m := range messages {
		switch {
		case m.Role == "assistant" && m.ToolCallID != "":
			step := &localapi.Step{CallID: m.ToolCallID, ToolName: m.ToolName, Code: bounded(m.Code.Text, m.Code.Bytes, limits.MaxCodeBytes), Status: localapi.StepRunning}
			steps[m.ToolCallID] = step
			out = append(out, row(m, localapi.RowStep, nil, step))
		case m.Role == "tool":
			step := steps[m.ToolCallID]
			if step == nil {
				// The call is outside the page: show the result alone.
				step = &localapi.Step{CallID: m.ToolCallID, ToolName: m.ToolName}
				out = append(out, row(m, localapi.RowStep, nil, step))
			}
			fillResult(step, m)
		case m.Text.Bytes == 0 && len(m.Attachments) == 0:
			// Empty assistant text accompanying tool calls carries nothing to show.
		default:
			kind := localapi.RowAssistant
			if m.Role == "user" {
				kind = localapi.RowUser
			}
			text := bounded(m.Text.Text, m.Text.Bytes, limits.MaxTextBytes)
			if m.Role == "user" {
				text = withoutFileLines(text, m.Files)
			}
			r := row(m, kind, &text, nil)
			r.Attachments = attachments(m)
			out = append(out, r)
		}
	}
	return out
}

func row(m store.MessageView, kind string, text *localapi.BoundedText, step *localapi.Step) localapi.Row {
	r := localapi.Row{ID: m.ID, Kind: kind, Text: text, Step: step, CreatedAt: nsTime(m.CreatedNS), RunID: m.RunID}
	if m.Source != nil {
		s := m.Source
		r.Source = &localapi.Source{Kind: s.Kind, Via: s.Via, ID: s.ID, Name: s.Name, Relation: s.Relation, Event: s.Event, JobKind: s.JobKind, Status: s.Status, Update: s.Update, WorkID: s.WorkID, RequestID: s.RequestID, OriginRequestID: s.OriginRequestID, ReplyTo: s.ReplyTo, Goal: s.Goal}
	}
	return r
}

// attachments numbers the inline images first, then the row's other files in
// input order; image names come from their file records.
func attachments(m store.MessageView) []localapi.Attachment {
	var out []localapi.Attachment
	for i, image := range m.Attachments {
		out = append(out, localapi.Attachment{Index: i, Kind: localapi.AttachmentImage, MIME: image.MIME, Bytes: image.Bytes})
	}
	named := 0
	for _, f := range m.Files {
		if !f.Inline {
			out = append(out, localapi.Attachment{Index: len(out), Kind: localapi.AttachmentFile, MIME: f.MIME, Bytes: int(f.Bytes), Name: f.Name})
		} else if named < len(m.Attachments) {
			out[named].Name = f.Name
			named++
		}
	}
	return out
}

// withoutFileLines drops the path lines the engine appended for the row's
// stored files from the shown text, when the text ends with exactly them.
func withoutFileLines(text localapi.BoundedText, files []input.File) localapi.BoundedText {
	if rest, ok := strings.CutSuffix(text.Text, input.FileLines(files)); ok && len(files) > 0 && !text.Truncated {
		text.Bytes -= len(text.Text) - len(rest)
		text.Text = rest
	}
	return text
}

func fillResult(step *localapi.Step, m store.MessageView) {
	max := limits.MaxTextBytes
	step.ResultMessageID = m.ID
	step.ImageCount = m.Images
	step.Attachments = attachments(m)
	step.Stdout, step.Stderr, step.Value, step.Error = clipped(m.Stdout, max), clipped(m.Stderr, max), clipped(m.Value, max), clipped(m.Error, max)
	structured := m.Stdout.Bytes+m.Stderr.Bytes+m.Value.Bytes+m.Error.Bytes > 0 || strings.HasPrefix(strings.TrimSpace(m.Text.Text), "{")
	switch {
	case !structured:
		step.Error = clipped(m.Text, max)
		step.Status = localapi.StepError
	case step.Error != nil && strings.HasPrefix(step.Error.Text, interruptedResult):
		step.Status = localapi.StepInterrupted
	case step.Error != nil:
		step.Status = localapi.StepError
	default:
		step.Status = localapi.StepOK
	}
}

func (s *server) snapshot(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	limit, err := intParam(r, "limit", limits.MaxPageRows, 1, limits.MaxPageRows)
	if err != nil {
		return err
	}
	// The version is read before the sections, so any later change has a
	// greater seq and is delivered to a subscriber started after this version.
	version := s.Instance + ":" + strconv.FormatUint(s.Hub.Seq(), 10)
	view, err := s.conversationView(ctx, id)
	if err != nil {
		return err
	}
	origin, err := s.origin(ctx, id)
	if err != nil {
		return err
	}
	catalog, err := s.catalog(ctx)
	if err != nil {
		return err
	}
	snapshot := localapi.Snapshot{Version: version, Conversation: s.project(ctx, view, origin, catalog)}
	if err = s.withReminders(ctx, id, &snapshot.Conversation); err != nil {
		return err
	}
	if err = s.withGoals(ctx, &snapshot.Conversation); err != nil {
		return err
	}
	if err = s.withAttention(ctx, id, &snapshot.Conversation); err != nil {
		return err
	}
	messages, more, err := s.olderPage(ctx, id, 0, limit)
	if err != nil {
		return err
	}
	snapshot.HasMore = more
	if snapshot.Rows, snapshot.Runs, err = s.transcript(ctx, id, messages); err != nil {
		return err
	}
	if s.Engine.Tasks != nil {
		if snapshot.Queue.Pending, snapshot.Queue.SteerPending, err = s.Host.QueueCounts(ctx, id); err != nil {
			return err
		}
		if snapshot.Queue.Items, err = s.queueItems(ctx, id); err != nil {
			return err
		}
	} else {
		snapshot.Queue.Items = []localapi.QueueItem{}
	}
	return writeJSON(w, http.StatusOK, snapshot)
}

func (s *server) history(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	limit, err := intParam(r, "limit", limits.MaxPageRows, 1, limits.MaxPageRows)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	var messages []store.MessageView
	page := localapi.HistoryPage{ConversationID: id}
	if query.Has("after") {
		after, parseErr := strconv.ParseInt(query.Get("after"), 10, 64)
		if parseErr != nil || after < 0 || query.Has("before") {
			return invalid("after must be a message id and excludes before")
		}
		messages, page.HasMore, err = s.newerPage(r.Context(), id, after, limit)
	} else {
		before, parseErr := strconv.ParseInt(query.Get("before"), 10, 64)
		if parseErr != nil || before < 0 {
			return invalid("before must be a message id (0 = newest)")
		}
		messages, page.HasMore, err = s.olderPage(r.Context(), id, before, limit)
	}
	if err != nil {
		return err
	}
	if len(messages) > 0 {
		page.OldestID, page.NewestID = messages[0].ID, messages[len(messages)-1].ID
	}
	if page.Rows, page.Runs, err = s.transcript(r.Context(), id, messages); err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, page)
}

// chat pages the Resident Chat (localapi.ChatPage); other conversations are
// not_found with reason not_resident.
func (s *server) chat(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	limit, err := intParam(r, "limit", limits.MaxPageRows, 1, limits.MaxPageRows)
	if err != nil {
		return err
	}
	query := r.URL.Query()
	reads := 0
	for _, name := range []string{"before", "after", "around"} {
		if query.Get(name) != "" {
			reads++
		}
	}
	if reads > 1 {
		return invalid("before, after and around exclude each other")
	}
	before, err := chatCursor(query.Get("before"))
	if err != nil {
		return err
	}
	after, err := chatCursor(query.Get("after"))
	if err != nil {
		return err
	}
	if _, err = s.conversationView(ctx, id); err != nil {
		return err
	}
	if _, err = s.Engine.Store.Resident(ctx, id); errors.Is(err, store.ErrNotFound) {
		e := notFound("Resident conversation")
		e.Body.Details = map[string]string{"reason": localapi.ReasonNotResident}
		return e
	} else if err != nil {
		return err
	}
	// The mark is read first: a reply committed between the two reads is in
	// the items but not yet in the mark, so it cannot be marked seen unshown.
	page := localapi.ChatPage{ConversationID: id, Items: []localapi.ChatItem{}}
	if page.LocalReply.MessageID, page.LocalReply.ActionSeq, err = s.Engine.Store.ResidentLocalReply(ctx, id); err != nil {
		return err
	}
	var window store.ResidentChatWindow
	switch {
	case query.Get("around") != "":
		window, err = s.Engine.Store.ResidentChatAround(ctx, id, query.Get("around"), limit)
		if errors.Is(err, store.ErrNotFound) {
			e := notFound("Chat item")
			e.Body.Details = map[string]string{"reason": localapi.ReasonNotInChat}
			return e
		}
	case after != (store.ResidentChatCursor{}):
		window, err = s.Engine.Store.ResidentChatAfter(ctx, id, after, limit)
	default:
		window.Entries, window.Older, window.HasOlder, err = s.Engine.Store.ResidentChat(ctx, id, before, limit)
	}
	if err != nil {
		return err
	}
	entries := window.Entries
	if err = s.Engine.Store.ResidentChatDetails(ctx, id, entries); err != nil {
		return err
	}
	page.HasMore, page.HasNewer = window.HasOlder, window.HasNewer
	if window.HasOlder {
		page.NextBefore = encodeChatCursor(window.Older)
	}
	if window.Newer != (store.ResidentChatCursor{}) {
		page.NextAfter = encodeChatCursor(window.Newer)
	}
	var ids []int64
	for _, e := range entries {
		if e.MessageID != 0 {
			ids = append(ids, e.MessageID)
		}
	}
	views, err := s.Engine.Store.MessageViews(ctx, id, ids, 1)
	if err != nil {
		return err
	}
	byID := make(map[int64]store.MessageView, len(views))
	for _, m := range views {
		byID[m.ID] = m
	}
	for _, e := range entries {
		text := bounded(e.Text, len(e.Text), limits.MaxTextBytes)
		item := localapi.ChatItem{Kind: e.Kind, Audience: e.Audience, RunID: e.RunID, MessageID: e.MessageID, ActionSeq: e.ActionSeq, ActionID: e.ActionID,
			TargetMessageID: e.TargetMessageID, Text: &text, Outcome: e.Outcome, CreatedAt: nsTime(e.CreatedNS), InputKey: e.InputKey}
		if q := e.Quote; q != nil {
			item.Quote = &localapi.ChatQuote{Key: q.Key, Author: q.Author, Text: q.Text, Missing: q.Missing}
		}
		for _, a := range e.Artifacts {
			item.Artifacts = append(item.Artifacts, localapi.Artifact{ID: a.ID, Name: a.Name, MIME: a.MIME, Bytes: a.Bytes, Caption: a.Caption, CreatedAt: time.Unix(0, a.CreatedNS).UTC(), Evicted: a.Evicted})
		}
		switch e.Kind {
		case localapi.ChatInput:
			item.Key = "m:" + strconv.FormatInt(e.MessageID, 10)
			item.Source = row(store.MessageView{Source: e.Source}, "", nil, nil).Source
			item.Attachments = attachments(byID[e.MessageID])
		case localapi.ChatFinal:
			item.Key = "f:" + strconv.FormatInt(e.MessageID, 10)
			item.Attachments = attachments(byID[e.MessageID])
		case localapi.ChatReaction:
			item.Key = "a:" + strconv.FormatInt(e.ActionSeq, 10)
			item.Emoji = emoji.Glyph(e.Text)
		default:
			item.Key = "a:" + strconv.FormatInt(e.ActionSeq, 10)
		}
		page.Items = append(page.Items, item)
	}
	if s.ChatReceipts != nil {
		if err = s.ChatReceipts(ctx, &page); err != nil {
			return err
		}
	}
	return writeJSON(w, http.StatusOK, page)
}

// chatCursor parses an opaque Chat cursor, zero for none.
func chatCursor(cursor string) (store.ResidentChatCursor, error) {
	var c store.ResidentChatCursor
	if cursor == "" {
		return c, nil
	}
	raw, decodeErr := base64.RawURLEncoding.DecodeString(cursor)
	parts := strings.Split(string(raw), ":")
	var parseErr error
	if decodeErr == nil && len(parts) == 3 {
		if c.NS, parseErr = strconv.ParseInt(parts[0], 10, 64); parseErr == nil {
			if c.Source, parseErr = strconv.Atoi(parts[1]); parseErr == nil {
				c.ID, parseErr = strconv.ParseInt(parts[2], 10, 64)
			}
		}
	}
	if decodeErr != nil || len(parts) != 3 || parseErr != nil || c == (store.ResidentChatCursor{}) {
		return store.ResidentChatCursor{}, invalid("invalid cursor")
	}
	return c, nil
}

func encodeChatCursor(c store.ResidentChatCursor) string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%d:%d:%d", c.NS, c.Source, c.ID))
}

func (s *server) work(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	root := r.PathValue("id")
	if _, err := s.conversationView(ctx, root); err != nil {
		return err
	}
	if s.Engine.Tasks == nil {
		return writeJSON(w, http.StatusOK, localapi.WorkTree{RootID: root, Agents: []localapi.WorkAgent{}})
	}
	tree, err := s.workTree(ctx, root, limits.MaxWorkAgents)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, tree)
}

func (s *server) jobs(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	filter := r.URL.Query().Get("conversation_id")
	list := localapi.JobList{Jobs: []localapi.Job{}}
	if s.Engine.Tasks == nil {
		return writeJSON(w, http.StatusOK, list)
	}
	jobs, err := s.Engine.Tasks.Jobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range jobs {
		if filter != "" && job.ConversationID != filter {
			continue
		}
		item := localapi.Job{ID: job.ID, Name: job.Name, Kind: job.Kind, ConversationID: job.ConversationID, Cron: job.Cron, IntervalSeconds: job.Interval.Seconds(),
			Timezone: job.Timezone, Enabled: job.Enabled, Cancelled: job.Cancelled, DeliveryMode: job.DeliveryMode, Source: job.Source}
		if !job.Next.IsZero() {
			next := job.Next.UTC()
			item.NextAt = &next
		}
		if occurrences, err := s.Engine.Tasks.Occurrences(ctx, job.ID); err == nil && len(occurrences) > 0 {
			last := occurrences[len(occurrences)-1]
			item.LastOccurrence = &localapi.Occurrence{ID: last.ID, Status: last.Status, ScheduledAt: last.ScheduledAt.UTC(), Error: boundedPtr(last.Error, limits.MaxTextBytes), DeliveryStatus: last.DeliveryStatus}
		}
		list.Jobs = append(list.Jobs, item)
	}
	return writeJSON(w, http.StatusOK, list)
}

func (s *server) shells(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	list := localapi.ShellList{Shells: []localapi.Shell{}}
	if s.Engine.Processes == nil {
		return writeJSON(w, http.StatusOK, list)
	}
	handles, err := s.Engine.Processes.List(ctx, id)
	if err != nil {
		return err
	}
	for _, h := range handles {
		list.Shells = append(list.Shells, shell(h.ID, h.OwnerID, h.Command, h.PID, h.Status, h.Running, h.ExitCode, h.Error, h.Persistent, h.Cwd, h.Generation, h.CreatedAt, h.FinishedAt))
	}
	return writeJSON(w, http.StatusOK, list)
}

func shell(id, owner, command string, pid int, status string, running bool, exit *int, failure string, persistent bool, cwd string, generation int64, created time.Time, finished *time.Time) localapi.Shell {
	out := localapi.Shell{ID: id, ConversationID: owner, Command: bounded(command, len(command), limits.MaxTextBytes).Text, PID: pid, Status: status, Running: running, ExitCode: exit,
		Error: bounded(failure, len(failure), limits.MaxTextBytes).Text, Persistent: persistent, Cwd: cwd, Generation: generation, CreatedAt: created.UTC()}
	if finished != nil {
		t := finished.UTC()
		out.FinishedAt = &t
	}
	return out
}

func (s *server) shellTail(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, shellID := r.PathValue("id"), r.PathValue("shell")
	lines, err := intParam(r, "lines", 50, 1, limits.MaxShellTailLines)
	if err != nil {
		return err
	}
	if s.Engine.Processes == nil {
		return notFound("shell")
	}
	h, err := s.Engine.Processes.Poll(ctx, id, shellID)
	if err != nil {
		// Poll is scoped by owner: another conversation's shell is not found.
		return notFound("shell")
	}
	text, err := s.Engine.Processes.Tail(ctx, id, shellID, lines)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, localapi.ShellTail{
		Shell: shell(h.ID, h.OwnerID, h.Command, h.PID, h.Status, h.Running, h.ExitCode, h.Error, h.Persistent, h.Cwd, h.Generation, h.CreatedAt, h.FinishedAt),
		Lines: lines, Output: tail(text, limits.MaxShellTailBytes)})
}

func (s *server) kernel(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	summary := localapi.KernelSummary{ConversationID: id, Variables: []localapi.KernelVariable{}, Omitted: []string{}, Live: s.Engine.KernelState(id).State}
	raw, err := s.Engine.Store.GetState(ctx, "kernel/"+id)
	if err != nil {
		return err
	}
	if len(raw) > 0 {
		var checkpoint kernel.Checkpoint
		if err = json.Unmarshal(raw, &checkpoint); err != nil {
			return err
		}
		summary.HasCheckpoint, summary.CheckpointVersion = true, checkpoint.Version
		for name, value := range checkpoint.Variables {
			summary.Variables = append(summary.Variables, localapi.KernelVariable{Name: name, Type: jsonType(value), Bytes: len(value)})
		}
		sort.Slice(summary.Variables, func(i, j int) bool { return summary.Variables[i].Name < summary.Variables[j].Name })
		if checkpoint.Omitted != nil {
			summary.Omitted = checkpoint.Omitted
		}
	}
	if generation, err := s.Engine.ProcessGeneration(ctx, id); err == nil {
		summary.Generation = generation
	}
	return writeJSON(w, http.StatusOK, summary)
}

func jsonType(value json.RawMessage) string {
	trimmed := strings.TrimSpace(string(value))
	if trimmed == "" {
		return "null"
	}
	switch trimmed[0] {
	case '{':
		return "object"
	case '[':
		return "array"
	case '"':
		return "string"
	case 't', 'f':
		return "boolean"
	case 'n':
		return "null"
	}
	return "number"
}

func (s *server) timings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	last, err := intParam(r, "last", 10, 1, limits.MaxTimingRuns)
	if err != nil {
		return err
	}
	runs, err := s.Engine.Store.RecentRuns(ctx, id, last)
	if errors.Is(err, store.ErrNotFound) {
		return notFound("conversation")
	}
	if errors.Is(err, store.ErrNoRunTimings) {
		return apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, "this home has no run timings yet")
	}
	if err != nil {
		return err
	}
	out := localapi.Timings{ConversationID: id, Runs: []localapi.RunTiming{}}
	for _, run := range runs {
		if run.Status == "running" {
			run.FinishedNS = 0
		}
		t := localapi.RunTiming{RunID: run.RunID, Status: run.Status, StartedNS: run.StartedNS, FinishedNS: run.FinishedNS, ModelCalls: run.ModelCalls, ModelNS: run.ModelNS,
			ToolCalls: run.ToolCalls, ToolNS: run.ToolNS, Failed: run.Failed}
		// Same arithmetic as cmd/stead/timing.go: unexplained time, not "model idle".
		if run.StartedNS > 0 && run.FinishedNS >= run.StartedNS {
			t.WallNS = run.FinishedNS - run.StartedNS
			t.IdleNS = t.WallNS - run.ModelNS - run.ToolNS
		}
		events, err := s.Engine.Store.RunEvents(ctx, run.RunID)
		if err != nil {
			return err
		}
		t.Usage = runUsage(events)
		out.Runs = append(out.Runs, t)
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) runEvents(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, runID := r.PathValue("id"), r.PathValue("run")
	owner, err := s.Engine.Store.RunConversation(ctx, runID)
	if errors.Is(err, store.ErrNotFound) || err == nil && owner != id {
		return notFound("run")
	}
	if err != nil {
		return err
	}
	events, err := s.Engine.Store.RunEvents(ctx, runID)
	if err != nil {
		return err
	}
	out := localapi.RunEvents{RunID: runID, Events: []localapi.RunEvent{}}
	for _, e := range events {
		out.Events = append(out.Events, localapi.RunEvent{Kind: e.Kind, Status: e.Status, StartedNS: e.StartedNS, FinishedNS: e.FinishedNS, Detail: e.Detail, Usage: parseUsage(e.Kind, e.Detail)})
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) model(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id := r.PathValue("id")
	if _, err := s.conversationView(ctx, id); err != nil {
		return err
	}
	provider, model, thinking, err := s.Engine.ConversationModel(ctx, id)
	if err != nil {
		return err
	}
	defaultProvider, defaultModel, defaultThinking := s.Engine.DefaultModel()
	return writeJSON(w, http.StatusOK, localapi.ModelState{ConversationID: id, Effective: localapi.ModelSelection{Provider: provider, Model: model, Thinking: thinking},
		Default: localapi.ModelSelection{Provider: defaultProvider, Model: defaultModel, Thinking: defaultThinking}, Applies: "next_run"})
}

func (s *server) models(w http.ResponseWriter, r *http.Request) error {
	catalog := localapi.ModelCatalog{Models: []localapi.CatalogModel{}}
	for _, m := range s.Engine.StandardCatalog() {
		catalog.Models = append(catalog.Models, localapi.CatalogModel{Provider: m.Provider, ID: m.ID, Name: m.Name, ContextWindow: m.ContextWindow,
			Input: m.Input, Reasoning: m.Reasoning, ThinkingLevels: provider.ThinkingLevels(m)})
	}
	return writeJSON(w, http.StatusOK, catalog)
}

func (s *server) contextSizes(w http.ResponseWriter, r *http.Request) error {
	return writeContextSizes(w, s.Engine.ContextChoices(r.Context(), r.URL.Query().Get("refresh") == "true"))
}

func (s *server) setContextSize(w http.ResponseWriter, r *http.Request) error {
	var p localapi.ContextSizeChoice
	if err := decodeStrict(r.Body, &p); err != nil {
		return err
	}
	choices, err := s.Engine.SetContextSize(p.Provider, p.Model, p.Size)
	if errors.Is(err, provider.ErrContextSize) {
		return invalid("%v", err)
	}
	if err != nil {
		return err
	}
	return writeContextSizes(w, choices)
}

func writeContextSizes(w http.ResponseWriter, choices []provider.ContextChoice) error {
	out := localapi.ContextSizes{Models: []localapi.ContextSize{}}
	for _, c := range choices {
		out.Models = append(out.Models, localapi.ContextSize{Provider: c.Provider, Model: c.Model, Current: c.Current, Standard: c.Standard, Maximum: c.Maximum, PriceAbove: c.PriceAbove, PriceNote: c.PriceNote})
	}
	return writeJSON(w, http.StatusOK, out)
}

// memoryRevision resolves "" to the current filtered HEAD.
func (s *server) memoryRevision(ctx context.Context, revision string) (string, error) {
	if s.Engine.Memory == nil {
		return "", apiError(http.StatusUnprocessableEntity, localapi.CodeUnsupported, "memory unavailable")
	}
	if revision != "" {
		return revision, nil
	}
	snapshot, err := s.Engine.Memory.Snapshot(ctx)
	return snapshot.Revision, err
}

func validRevision(revision string) bool {
	if revision == "" {
		return true
	}
	if len(revision) != 40 && len(revision) != 64 {
		return false
	}
	for _, r := range revision {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func (s *server) memoryTree(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	revision, dir := r.URL.Query().Get("revision"), r.URL.Query().Get("dir")
	if !validRevision(revision) {
		return invalid("revision must be a full commit id")
	}
	revision, err := s.memoryRevision(ctx, revision)
	if err != nil {
		return err
	}
	listing, err := s.Engine.Memory.ListAt(ctx, revision, dir)
	if err != nil {
		// Invalid and missing directories and revisions look the same.
		return notFound("memory directory")
	}
	out := localapi.MemoryListing{Revision: listing.Revision, Dir: listing.Dir, Entries: []localapi.MemoryEntry{}, Total: listing.Total}
	if out.Revision == "" {
		out.Revision = revision
	}
	out.Index = boundedPtr(listing.Index, limits.MaxMemoryBytes)
	for _, e := range listing.Entries {
		out.Entries = append(out.Entries, localapi.MemoryEntry{Path: e.Path, Directory: e.Directory, Description: e.Description, LastEdited: e.LastEdited})
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) memoryStats(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	revision := r.URL.Query().Get("revision")
	if !validRevision(revision) {
		return invalid("revision must be a full commit id")
	}
	revision, err := s.memoryRevision(ctx, revision)
	if err != nil {
		return err
	}
	stats, err := s.Engine.MemoryStats(ctx, revision)
	if err != nil {
		return err
	}
	out := localapi.MemoryStats{Revision: stats.Revision, TrackingSince: stats.TrackingSince, Days: []localapi.MemoryDay{}, Entries: []localapi.MemoryStat{}, Total: stats.Total}
	for _, d := range stats.Days {
		out.Days = append(out.Days, localapi.MemoryDay{Date: d.Date, Reads: d.Reads})
	}
	for _, e := range stats.Entries {
		out.Entries = append(out.Entries, localapi.MemoryStat{Path: e.Path, Reads: e.Reads, Reads7d: e.Reads7d, Reads30d: e.Reads30d,
			LastRead: e.LastRead, LastEdited: e.LastEdited, AlwaysLoaded: e.AlwaysLoaded})
	}
	return writeJSON(w, http.StatusOK, out)
}

func (s *server) memoryFile(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	revision, path := r.URL.Query().Get("revision"), r.URL.Query().Get("path")
	if !validRevision(revision) {
		return invalid("revision must be a full commit id")
	}
	if path == "" {
		return notFound("memory file")
	}
	revision, err := s.memoryRevision(ctx, revision)
	if err != nil {
		return err
	}
	content, err := s.Engine.Memory.ReadAt(ctx, revision, path)
	if err != nil {
		return notFound("memory file")
	}
	return writeJSON(w, http.StatusOK, localapi.MemoryFile{Revision: revision, Path: path, Content: bounded(content, len(content), limits.MaxMemoryBytes)})
}
