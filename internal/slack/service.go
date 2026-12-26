package slack

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	contextmanager "github.com/nickspopov/stead/internal/context"
	"github.com/nickspopov/stead/internal/input"
	"github.com/nickspopov/stead/internal/store"
)

type Handler interface {
	StartConversation(context.Context) (string, error)
	Respond(context.Context, string, string) (string, error)
	Cancel(string) error
}
type Config struct {
	BotToken, AppToken, OwnerUserID, WorkspaceID, DBPath string
	// PeerUserIDs are other agents' Slack user IDs. Their app mentions and DMs reach the agent
	// with a sender label; plain channel/thread messages are ignored to avoid bot reply loops.
	PeerUserIDs []string
	// Command is the owner's slash command; "" is "/stead".
	Command string
	// ChannelMentionOnly: plain owner channel messages never wake the agent, only
	// app mentions do; DMs always wake. Needed when several agents share a channel.
	ChannelMentionOnly bool
	// ConnectionChanged, when set, is called after the Socket Mode connection opens or closes.
	ConnectionChanged func()
	// APIURL and HTTPClient allow deterministic transport tests. Production uses Slack HTTPS.
	APIURL      string
	ArtifactDir string
	HTTPClient  *http.Client
	// Deprecated: ignored. Native status is independent; draft placeholders are disabled.
	NativeStreaming bool
}
type AgentStatus string

const (
	StatusProcessing AgentStatus = "processing"
	StatusActive     AgentStatus = "active"
	StatusSuspended  AgentStatus = "suspended"
	StatusClosed     AgentStatus = "closed"
)

type Status struct {
	Connected          bool
	ActiveConversation string
	Ledger             string
	LastWarning        string
}
type Service struct {
	cfg            Config
	handler        Handler
	ledger         *ledger
	client         *http.Client
	mu             sync.Mutex
	routeMu        sync.Mutex
	statusMu       sync.Mutex
	statusRevision map[string]statusRevision
	namesMu        sync.Mutex
	channelNames   map[string]string
	userNames      map[string]string
	userDirectory  directory // users.list cache for slack.users and slack.members
	identityMu     sync.Mutex
	// botUser and botID identify this app's own messages; see identity.
	botUser, botID string
	connected      bool
	active         string
	activeSeq      int64
	activeCancel   context.CancelFunc
	activeEvent    inbound
	lastWarning    string
	cancel         context.CancelFunc
	done           chan struct{}
	closed         bool
}

func New(cfg Config, h Handler) (*Service, error) {
	if h == nil || cfg.BotToken == "" || cfg.AppToken == "" || cfg.OwnerUserID == "" || cfg.WorkspaceID == "" {
		return nil, errors.New("Slack requires handler, bot/app tokens and explicit owner/workspace IDs")
	}
	if cfg.ArtifactDir == "" {
		cfg.ArtifactDir = filepath.Join(filepath.Dir(cfg.DBPath), "artifacts")
	}
	artifactDir, err := filepath.Abs(cfg.ArtifactDir)
	if err != nil {
		return nil, fmt.Errorf("Slack artifact directory: %w", err)
	}
	cfg.ArtifactDir = artifactDir
	if cfg.APIURL == "" {
		cfg.APIURL = "https://slack.com/api/"
	}
	if cfg.Command == "" {
		cfg.Command = "/stead"
	}
	if !strings.HasSuffix(cfg.APIURL, "/") {
		cfg.APIURL += "/"
	}
	l, err := openLedger(cfg.DBPath)
	if err != nil {
		return nil, err
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	// Never forward Authorization through redirects, including file/API failures.
	copyClient := *client
	copyClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Service{cfg: cfg, handler: h, ledger: l, client: &copyClient, statusRevision: make(map[string]statusRevision), channelNames: map[string]string{}, userNames: map[string]string{}}, nil
}

// ArtifactDir returns the effective absolute staging directory used by the transport.
// It does not create the directory or grant access outside it.
func (s *Service) ArtifactDir() string { return s.cfg.ArtifactDir }

func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
	return s.ledger.close()
}
func (s *Service) Run(ctx context.Context) error {
	s.mu.Lock()
	if s.closed || s.done != nil {
		s.mu.Unlock()
		return errors.New("Slack service already run or closed")
	}
	ctx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	done := s.done
	s.mu.Unlock()
	defer close(done)
	defer cancel()
	if err := s.reconcile(ctx); err != nil {
		return err
	}
	s.identity(ctx)
	errorsCh := make(chan error, 4)
	var wg sync.WaitGroup
	for _, fn := range []func(context.Context) error{s.foreground, s.controls, s.deliver, s.socketLoop} {
		wg.Add(1)
		go func(fn func(context.Context) error) { defer wg.Done(); errorsCh <- fn(ctx) }(fn)
	}
	err := <-errorsCh
	cancel()
	wg.Wait()
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
func (s *Service) Status(ctx context.Context) (Status, error) {
	counts, err := s.ledger.counts(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Connected: s.connected, ActiveConversation: s.active, Ledger: counts, LastWarning: s.lastWarning}, err
}

// Connected reports the Socket Mode connection without touching the ledger.
func (s *Service) Connected() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connected
}
func (s *Service) setConnected(connected bool) {
	s.mu.Lock()
	s.connected = connected
	s.mu.Unlock()
	if s.cfg.ConnectionChanged != nil {
		s.cfg.ConnectionChanged()
	}
}
func (s *Service) warning(msg string) { s.mu.Lock(); s.lastWarning = msg; s.mu.Unlock() }
func (s *Service) Stop(conversationID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == conversationID {
		// Public cancellation is fenced durably too, even if Handler ignores its context.
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := s.ledger.db.ExecContext(ctx, `UPDATE inbox SET state='cancelled' WHERE (seq=? OR steer_root=?) AND state='running'`, s.activeSeq, s.activeSeq); err != nil {
			return err
		}
		if s.activeCancel != nil {
			s.activeCancel()
		}
	}
	// Managed background work can remain after the Slack turn has finished.
	return s.handler.Cancel(conversationID)
}
func wait(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// resolve routes ordinary input; Resident input carries its route from receipt.
func (s *Service) resolve(ctx context.Context, e inbound) (route, error) {
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	resident, err := s.resident(ctx)
	if err != nil {
		return route{}, err
	}
	r, err := s.ordinaryAlias(ctx, aliasKey(e), resident)
	if err == nil {
		return r, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return r, err
	}
	if e.Direct && e.Thread != "" {
		root := e
		root.Thread = ""
		r, err = s.ordinaryAlias(ctx, aliasKey(root), resident)
		if err == nil {
			return r, s.ledger.bind(ctx, aliasKey(e), r)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return r, err
		}
	}
	if !e.Direct && e.Kind != "mention" {
		return r, sql.ErrNoRows
	}
	id, err := s.handler.StartConversation(ctx)
	if err != nil {
		return r, err
	}
	r = route{ID: newID(), Conversation: id, Channel: e.Channel, Thread: e.Thread}
	if r.Thread == "" {
		r.Thread = e.TS
	}
	if !e.Direct && e.Thread == "" {
		e.Thread = e.TS
	}
	// A DM's root alias is continuous; individual threads preserve their original binding.
	if e.Direct {
		root := e
		root.Thread = ""
		if err = s.ledger.bind(ctx, aliasKey(root), r); err != nil {
			return r, err
		}
	}
	return r, s.ledger.bind(ctx, aliasKey(e), r)
}

// BindPostedRoute binds the thread of a message posted by conversation (slack.post) as a
// route of that conversation, unless the thread already has an alias, so owner replies there
// wake it. The binding is reply-only: it does not change the conversation's origin or its
// canonical delivery route. A Resident post binds a route of the current epoch, and none
// unless the Resident is On; a binding to an ended Resident epoch does not block. seen_ts starts at ts for a newly bound thread. ts is recorded as
// posted by conversation, so other conversations see it in thread history. thread is the thread the message was posted into, or "" for a top-level post.
func (s *Service) BindPostedRoute(ctx context.Context, conversation, channel, thread, ts string) error {
	if thread == "" {
		thread = ts
	}
	key := s.cfg.WorkspaceID + "/" + channel + "/" + thread
	s.routeMu.Lock()
	defer s.routeMu.Unlock()
	if _, err := s.ledger.db.ExecContext(ctx, `INSERT OR IGNORE INTO posts(channel,ts,conversation) VALUES(?,?,?)`, channel, ts, conversation); err != nil {
		return err
	}
	resident, err := s.resident(ctx)
	if err != nil {
		return err
	}
	r := route{ID: newID(), Conversation: conversation, Channel: channel, Thread: thread, ReplyOnly: true}
	if conversation == resident.Conversation {
		if resident.Epoch == 0 {
			return nil
		}
		r.ResidentEpoch = resident.Epoch
	}
	existing, err := s.ledger.byAlias(ctx, key)
	if err == nil && resident.stale(existing) {
		if _, err = s.ledger.db.ExecContext(ctx, `DELETE FROM aliases WHERE key=? AND route_id=?`, key, existing.ID); err != nil {
			return err
		}
		err = sql.ErrNoRows
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err = s.ledger.bind(ctx, key, r); err != nil {
		return err
	}
	return s.ledger.markSeen(ctx, key, ts)
}

func (s *Service) foreground(ctx context.Context) error {
	for {
		q, err := s.ledger.next(ctx, false)
		if errors.Is(err, sql.ErrNoRows) {
			if err = wait(ctx, 100*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if q.Event.Kind == "file_shared" {
			if err = s.sharedFile(ctx, q); err != nil {
				return err
			}
			continue
		}
		var r route
		if q.Event.SourceSeq > 0 {
			var state, routeID string
			err = s.ledger.db.QueryRowContext(ctx, `SELECT state,route_id FROM inbox WHERE seq=?`, q.Event.SourceSeq).Scan(&state, &routeID)
			if err != nil {
				return err
			}
			if state != "done" {
				if err = s.ledger.markEvent(ctx, q, "ignored", "source did not complete successfully; no replay"); err != nil {
					return err
				}
				continue
			}
			r, err = s.ledger.byID(ctx, routeID)
		} else if q.ResidentEpoch > 0 {
			r, err = s.ledger.byID(ctx, q.RouteID)
		} else {
			r, err = s.resolve(ctx, q.Event)
		}
		if errors.Is(err, sql.ErrNoRows) {
			if err = s.ledger.ignore(ctx, q); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("Slack route: %w", err)
		}
		if q.ResidentEpoch > 0 {
			_, live, err := s.residentRoute(ctx, q)
			if err != nil {
				return err
			}
			if !live {
				if err = s.ledger.markEvent(ctx, q, "ignored", residentFencedNote); err != nil {
					return err
				}
				continue
			}
		}
		// Persist top-level reply thread aliases before dispatch; future /new does not steal them.
		if q.Event.Thread == "" {
			alias := q.Event
			alias.Thread = q.Event.TS
			if err = s.ledger.bind(ctx, aliasKey(alias), r); err != nil {
				return err
			}
		}
		s.mu.Lock()
		claimed, err := s.ledger.claim(ctx, q, r)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		if !claimed {
			s.mu.Unlock()
			continue
		}
		turnCtx, turnCancel := context.WithCancel(ctx)
		s.active = r.Conversation
		s.activeSeq = q.Seq
		s.activeCancel = turnCancel
		s.activeEvent = q.Event
		s.mu.Unlock()
		steering := noSteering
		if q.ResidentEpoch == 0 {
			s.setStatus(ctx, q.Event, StatusProcessing, q.Seq)
			steering = s.steering(q, r)
		}
		turnCtx = residentInput(input.WithAttachmentUpdate(input.WithPeer(turnCtx, s.peer(q.Event)), q.Event.Kind == "attachment_update"), q)
		input := s.inputContext(turnCtx, q.Event, r.Conversation) + q.Event.Text
		attachments := s.attachments(turnCtx, q.Event.Files)
		var text string
		var respondErr error
		if h, ok := s.handler.(SteeringHandler); ok {
			text, respondErr = h.RespondSteered(turnCtx, r.Conversation, s.ledger.inputID(q.Seq), input, attachments, steering)
		} else if h, ok := s.handler.(RecoverableHandler); ok {
			if len(attachments) > 0 {
				text, respondErr = h.RespondInputWithAttachments(turnCtx, r.Conversation, s.ledger.inputID(q.Seq), input, attachments)
			} else {
				text, respondErr = h.RespondInput(turnCtx, r.Conversation, s.ledger.inputID(q.Seq), input)
			}
		} else if h, ok := s.handler.(AttachmentHandler); ok && len(attachments) > 0 {
			text, respondErr = h.RespondWithAttachments(turnCtx, r.Conversation, input, attachments)
		} else {
			for _, a := range attachments {
				input += fmt.Sprintf("\n[Slack attachment %q MIME=%q staged_path=%q error=%q]", a.Name, a.MIME, a.Path, a.Error)
			}
			text, respondErr = s.handler.Respond(turnCtx, r.Conversation, input)
		}
		turnCancel()
		s.mu.Lock()
		s.active = ""
		s.activeSeq = 0
		s.activeCancel = nil
		s.mu.Unlock()
		if q.ResidentEpoch > 0 {
			if respondErr != nil && ctx.Err() != nil {
				return ctx.Err()
			}
			if err = s.finishResident(ctx, q, respondErr); err != nil {
				return err
			}
			continue
		}
		if respondErr != nil {
			if ctx.Err() != nil {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 3*time.Second)
				s.setStatus(closeCtx, q.Event, StatusClosed, q.Seq)
				closeCancel()
				return ctx.Err()
			}
			q.Failed = true
			text = executionFailure(respondErr)
			s.warning("engine execution failed")
		}
		if err = s.ledger.finish(ctx, q, text, true); err != nil {
			return err
		}
		s.setStatus(ctx, q.Event, StatusActive, q.Seq)
	}
}

// executionFailure exposes only known compaction reasons, numeric measurements
// and a known store Failure label. Provider errors may contain credentials or
// source content, so never render them.
func executionFailure(err error) string {
	var compactErr *contextmanager.CompactionError
	if !errors.As(err, &compactErr) {
		var failure interface {
			error
			RunFailure() string
		}
		if errors.As(err, &failure) {
			if label := failure.RunFailure(); store.KnownFailure(label) {
				if label == store.FailureHostInstructions {
					return "Execution failed (host/instructions): the agent's Instructions record is damaged. Open the Agent window, section Instructions, and replace it."
				}
				return fmt.Sprintf("Execution failed (%s). Check local diagnostics; no automatic replay was attempted.", label)
			}
		}
		return "Execution failed. Check local diagnostics; no automatic replay was attempted."
	}
	reason := "context compaction could not complete"
	if compactErr.Kind == "empty" {
		reason = "the summary was empty"
	}
	return fmt.Sprintf("Execution stopped: %s (summary calls: %d). Source history was preserved. No automatic tool replay was attempted. Check local diagnostics with `stead context status --home PATH --conversation ID`.", reason, compactErr.Attempts)
}

func (s *Service) controls(ctx context.Context) error {
	for {
		q, err := s.ledger.next(ctx, true)
		if errors.Is(err, sql.ErrNoRows) {
			if err = wait(ctx, 50*time.Millisecond); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		text, err := s.control(ctx, &q)
		if err != nil {
			return err
		}
		// Control texts name /stead; this agent's slash command may differ.
		text = strings.ReplaceAll(text, "/stead ", s.cfg.Command+" ")
		if err = s.ledger.finish(ctx, q, text, false); err != nil {
			return err
		}
	}
}

const helpText = "Stead owner controls: /stead help; /stead status; /stead stop ROUTE_ID; /stead new ROUTE_ID (or new dm in a DM); /stead model [provider/model [thinking]] for this DM route; /stead resident message TEXT in your DM with the app starts a Resident request thread. status lists immutable route IDs. Stop cancels work and queued input received before the command; it cannot undo external side effects. New preserves historical thread bindings."

func (s *Service) control(ctx context.Context, qp *queued) (string, error) {
	q := *qp
	e := q.Event
	if e.Kind == "stop" && e.Text == "" {
		r, err := s.ledger.byAlias(ctx, aliasKey(e))
		if errors.Is(err, sql.ErrNoRows) {
			return "No bound session to stop.", nil
		}
		if err != nil {
			return "", err
		}
		if stale, err := s.staleResident(ctx, r); stale || err != nil {
			return staleResidentText, err
		}
		return s.cancelRoute(ctx, q, r)
	}
	args := strings.Fields(e.Text)
	if len(args) == 0 || args[0] == "help" {
		return helpText, nil
	}
	switch args[0] {
	case "status":
		status, err := s.Status(ctx)
		if err != nil {
			return "", err
		}
		rows, err := s.ledger.db.QueryContext(ctx, `SELECT id,channel,thread FROM routes ORDER BY rowid DESC LIMIT 20`)
		if err != nil {
			return "", err
		}
		defer rows.Close()
		out := fmt.Sprintf("Connected: %t. %s. Warning: %s", status.Connected, status.Ledger, status.LastWarning)
		for rows.Next() {
			var id, channel, thread string
			if err = rows.Scan(&id, &channel, &thread); err != nil {
				return "", err
			}
			out += fmt.Sprintf("\nRoute %s: %s thread=%s", id, channel, thread)
		}
		return out, rows.Err()
	case "stop", "new":
		if len(args) != 2 {
			return "Explicit target required. " + helpText, nil
		}
		var r route
		var err error
		if args[0] == "new" && args[1] == "dm" && e.Direct {
			root := e
			root.Thread = ""
			r, err = s.ledger.byAlias(ctx, aliasKey(root))
			if errors.Is(err, sql.ErrNoRows) {
				r = route{Channel: e.Channel}
				err = nil
			}
		} else {
			r, err = s.ledger.byID(ctx, args[1])
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "Unknown target. Run /stead status for route IDs.", nil
		}
		if err != nil {
			return "", err
		}
		if stale, err := s.staleResident(ctx, r); stale || err != nil {
			return staleResidentText, err
		}
		if args[0] == "stop" {
			return s.cancelRoute(ctx, q, r)
		}
		s.routeMu.Lock()
		defer s.routeMu.Unlock()
		id, err := s.handler.StartConversation(ctx)
		if err != nil {
			return "", err
		}
		qp.Event.NewConversation = id
		qp.Event.NewRouteID = newID()
		// Root DM alias switches only after accepted visible anchor. Channel threads keep all old aliases.
		qp.Event.Channel = r.Channel
		qp.Event.NewAlias = e.Workspace + "/" + r.Channel
		if strings.HasPrefix(r.Channel, "D") {
			qp.Event.NewAlias += "/"
		}
		return "New conversation. Route " + qp.Event.NewRouteID + ". Earlier threads keep their conversations.", nil
	case "model":
		return s.modelControl(ctx, e, args[1:])
	case "resident":
		return s.residentCommand(ctx, qp)
	default:
		return helpText, nil
	}
}
func (s *Service) cancelRoute(ctx context.Context, q queued, r route) (string, error) {
	// Persist cancellation before cancelling the host; later completion cannot enqueue an answer.
	if err := s.ledger.cancelRoute(ctx, r, q.Event.Workspace, q.Seq); err != nil {
		return "", err
	}
	statusEvent := q.Event
	s.mu.Lock()
	cancelHost := s.active != r.Conversation || s.activeSeq <= q.Seq
	if s.active == r.Conversation && s.activeSeq <= q.Seq {
		statusEvent = s.activeEvent
		if s.activeCancel != nil {
			s.activeCancel()
		}
	}
	if cancelHost {
		if err := s.handler.Cancel(r.Conversation); err != nil {
			s.mu.Unlock()
			return "Cancellation persisted; host cancellation failed. Check diagnostics.", nil
		}
	}
	s.mu.Unlock()
	s.setStatus(ctx, statusEvent, StatusActive, q.Seq)
	return "Stopped current and queued work for route " + r.ID + " through this command. External side effects are not undone.", nil
}

type statusRevision struct {
	Seq    int64
	Status AgentStatus
}

func (s *Service) setStatus(ctx context.Context, e inbound, status AgentStatus, seq int64) {
	thread := e.Thread
	if thread == "" {
		thread = e.TS
	}
	if thread == "" {
		return
	}
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	key := e.Channel + "/" + thread
	current := s.statusRevision[key]
	if seq < current.Seq || (seq == current.Seq && (current.Status == StatusActive || current.Status == StatusClosed) && status == StatusProcessing) {
		return
	}
	s.statusRevision[key] = statusRevision{Seq: seq, Status: status}
	_, err := s.api(ctx, "agents.sessions.setStatus", s.cfg.BotToken, map[string]any{"channel_id": e.Channel, "thread_ts": thread, "status": status, "initiator_user_id": s.cfg.OwnerUserID})
	if err != nil {
		s.warning("native agent status unavailable: " + safeAPIError(err))
	}
}

// Decode authorized Slack events without retaining raw envelopes or response_url secrets.
func (s *Service) normalize(raw []byte) (*inbound, error) {
	var envelope struct {
		Type, EnvelopeID string
		Payload          json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	var p struct {
		Type      string `json:"type"`
		TeamID    string `json:"team_id"`
		EventID   string `json:"event_id"`
		UserID    string `json:"user_id"`
		ChannelID string `json:"channel_id"`
		TriggerID string `json:"trigger_id"`
		Command   string `json:"command"`
		Text      string `json:"text"`
		Event     struct {
			Type, User, Channel, Text, TS, Subtype string
			UserID                                 string       `json:"user_id"`
			ChannelID                              string       `json:"channel_id"`
			FileID                                 string       `json:"file_id"`
			Files                                  []Attachment `json:"files"`
			ThreadTS                               string       `json:"thread_ts"`
			ChannelType                            string       `json:"channel_type"`
			BotID                                  string       `json:"bot_id"`
		} `json:"event"`
	}
	if err := json.Unmarshal(envelope.Payload, &p); err != nil {
		return nil, err
	}
	if p.TeamID != s.cfg.WorkspaceID {
		return nil, nil
	}
	if p.Command != "" {
		if p.Command != s.cfg.Command || p.UserID != s.cfg.OwnerUserID {
			return nil, nil
		}
		e := &inbound{Kind: "command", EventID: "slash/" + p.TriggerID, Workspace: p.TeamID, User: p.UserID, Channel: p.ChannelID, Text: p.Text, Direct: strings.HasPrefix(p.ChannelID, "D")}
		if strings.HasPrefix(strings.TrimSpace(p.Text), "stop ") {
			e.Kind = "stop"
		}
		return e, nil
	}
	ev := p.Event
	if ev.Type == "file_shared" {
		if ev.UserID != s.cfg.OwnerUserID || ev.FileID == "" || p.EventID == "" {
			return nil, nil
		}
		return &inbound{Kind: "file_shared", EventID: p.EventID, Workspace: p.TeamID, User: ev.UserID, Channel: ev.ChannelID, Files: []Attachment{{ID: ev.FileID}}}, nil
	}
	peer := ev.User != s.cfg.OwnerUserID && slices.Contains(s.cfg.PeerUserIDs, ev.User)
	if peer {
		direct := ev.Type == "message" && (ev.ChannelType == "im" || strings.HasPrefix(ev.Channel, "D"))
		if (ev.Type != "app_mention" && !direct) || (ev.Subtype != "" && ev.Subtype != "bot_message") {
			return nil, nil
		}
		ev.Files = nil
		ev.Text = fmt.Sprintf("[Slack message from peer agent <@%s>, not the owner]\n%s", ev.User, ev.Text)
	} else if ev.User != s.cfg.OwnerUserID || ev.BotID != "" || (ev.Subtype != "" && ev.Subtype != "file_share") {
		return nil, nil
	} else if ev.Type == "message" && ev.ChannelType != "im" && !strings.HasPrefix(ev.Channel, "D") && strings.Contains(ev.Text, "<@") {
		// An owner channel message that mentions someone is addressed to them; a mention of
		// this bot arrives separately as app_mention for the same ts.
		return nil, nil
	} else if s.cfg.ChannelMentionOnly && ev.Type == "message" && ev.ChannelType != "im" && !strings.HasPrefix(ev.Channel, "D") {
		return nil, nil
	}
	if p.EventID == "" {
		return nil, nil
	}
	e := &inbound{Kind: "message", EventID: p.EventID, Workspace: p.TeamID, User: ev.User, Channel: ev.Channel, Thread: ev.ThreadTS, TS: ev.TS, Text: ev.Text, Files: ev.Files, Direct: ev.ChannelType == "im" || strings.HasPrefix(ev.Channel, "D")}
	switch ev.Type {
	case "message":
	case "app_mention":
		e.Kind = "mention"
	case "agent_session_stopped":
		e.Kind = "stop"
		e.Text = ""
	default:
		return nil, nil
	}
	if e.Channel == "" {
		return nil, nil
	}
	if e.Kind != "stop" && e.TS == "" {
		return nil, nil
	}
	if len(e.Files) > maxAttachments {
		return nil, errors.New("Slack attachment count exceeds 10")
	}
	for i := range e.Files {
		e.Files[i].Path = ""
		e.Files[i].Error = ""
	}
	if len(e.Text) > 256*1024 {
		return nil, errors.New("Slack text exceeds ingress limit")
	}
	return e, nil
}
