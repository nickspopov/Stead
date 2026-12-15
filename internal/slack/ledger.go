// Package slack implements the owner-only Slack transport. Its ledger is not conversation history.
package slack

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	_ "modernc.org/sqlite"
)

type inbound struct {
	Kind                                  string       `json:"kind"`
	EventID                               string       `json:"event_id"`
	Workspace                             string       `json:"workspace"`
	User                                  string       `json:"user"`
	Channel                               string       `json:"channel"`
	Thread                                string       `json:"thread"`
	TS                                    string       `json:"ts"`
	Text                                  string       `json:"text"`
	Direct                                bool         `json:"direct"`
	Files                                 []Attachment `json:"files,omitempty"`
	SourceSeq                             int64        `json:"source_seq,omitempty"`
	NewConversation, NewRouteID, NewAlias string
}
type route struct {
	ID, Conversation, Channel, Thread string
	// ReplyOnly routes (from slack.post) only route owner replies; they never make the
	// conversation Slack-origin nor serve as its canonical delivery anchor.
	ReplyOnly bool
	// ResidentEpoch is the Resident epoch the route was bound in; 0 is an ordinary route.
	ResidentEpoch int64
}
type queued struct {
	Seq       int64
	Body      string
	Event     inbound
	Failed    bool
	Recovered bool
	// ResidentEpoch is the admission decision stored at receipt: the Resident
	// epoch the input was addressed to, 0 for ordinary input. RouteID is set at
	// receipt for Resident input.
	ResidentEpoch int64
	RouteID       string
}
type delivery struct {
	ID, Channel, Thread, Text, User, FilePath, Operation, StreamTS string
	InboxSeq                                                       int64
	Markdown                                                       bool
}
type ledger struct {
	db   *sql.DB
	lock *os.File
	mu   sync.Mutex
	id   string
}

func newID() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}
func openLedger(path string) (*ledger, error) {
	if path == "" || path == ":memory:" {
		return nil, errors.New("Slack requires a durable DBPath")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("Slack ledger already owned by another process")
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		lock.Close()
		return nil, err
	}
	if err = file.Chmod(0600); err != nil {
		file.Close()
		lock.Close()
		return nil, err
	}
	if err = file.Close(); err != nil {
		lock.Close()
		return nil, err
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	db.SetMaxOpenConns(1)
	l := &ledger{db: db, lock: lock}
	_, err = db.Exec(`PRAGMA busy_timeout=5000; PRAGMA journal_mode=WAL; PRAGMA synchronous=FULL;
 CREATE TABLE IF NOT EXISTS transport_metadata (key TEXT PRIMARY KEY,value TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS receipts (id TEXT PRIMARY KEY);
 CREATE TABLE IF NOT EXISTS inbox (seq INTEGER PRIMARY KEY AUTOINCREMENT, physical TEXT UNIQUE NOT NULL, body TEXT NOT NULL, kind TEXT NOT NULL, channel TEXT NOT NULL, thread TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'pending', route_id TEXT NOT NULL DEFAULT '', source_seq INTEGER NOT NULL DEFAULT 0, error TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS routes (id TEXT PRIMARY KEY, conversation TEXT NOT NULL, channel TEXT NOT NULL, thread TEXT NOT NULL, reply_only INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS aliases (key TEXT PRIMARY KEY, route_id TEXT NOT NULL REFERENCES routes(id), seen_ts TEXT NOT NULL DEFAULT '');
 CREATE TABLE IF NOT EXISTS posts (channel TEXT NOT NULL, ts TEXT NOT NULL, conversation TEXT NOT NULL, PRIMARY KEY(channel,ts));
 CREATE TABLE IF NOT EXISTS outbox (id TEXT PRIMARY KEY, inbox_seq INTEGER, part INTEGER, channel TEXT NOT NULL, thread TEXT NOT NULL, text TEXT NOT NULL, user_id TEXT NOT NULL DEFAULT '', file_path TEXT NOT NULL DEFAULT '', operation TEXT NOT NULL DEFAULT 'post', stream_ts TEXT NOT NULL DEFAULT '', new_conversation TEXT NOT NULL DEFAULT '', new_route_id TEXT NOT NULL DEFAULT '', new_alias TEXT NOT NULL DEFAULT '', dedup_key TEXT UNIQUE, state TEXT NOT NULL DEFAULT 'pending', message_ts TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', next_try INTEGER NOT NULL DEFAULT 0, markdown INTEGER NOT NULL DEFAULT 1, UNIQUE(inbox_seq,part));
 CREATE INDEX IF NOT EXISTS inbox_dispatch ON inbox(state,seq);
 CREATE INDEX IF NOT EXISTS outbox_dispatch ON outbox(state,next_try);
 UPDATE outbox SET state='unknown',error='Host restarted during send; automatic retry disabled' WHERE state='sending';
 UPDATE outbox SET state='pending' WHERE state='claimed';`)
	if err != nil {
		l.close()
		return nil, err
	}
	if _, err = db.Exec(`INSERT OR IGNORE INTO transport_metadata(key,value) VALUES('ledger_id',?)`, newID()); err != nil {
		l.close()
		return nil, err
	}
	if err = db.QueryRow(`SELECT value FROM transport_metadata WHERE key='ledger_id'`).Scan(&l.id); err != nil {
		l.close()
		return nil, err
	}
	// Additive transport-only schema upgrade for an already-used text baseline ledger.
	for _, column := range []string{"operation TEXT NOT NULL DEFAULT 'post'", "stream_ts TEXT NOT NULL DEFAULT ''", "markdown INTEGER NOT NULL DEFAULT 1"} {
		name := strings.Fields(column)[0]
		rows, e := db.Query(`PRAGMA table_info(outbox)`)
		if e != nil {
			l.close()
			return nil, e
		}
		found := false
		for rows.Next() {
			var cid, notnull, pk int
			var n, typ string
			var def any
			if e = rows.Scan(&cid, &n, &typ, &notnull, &def, &pk); e != nil {
				rows.Close()
				l.close()
				return nil, e
			}
			if n == name {
				found = true
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			l.close()
			return nil, e
		}
		if !found {
			if _, e = db.Exec(`ALTER TABLE outbox ADD COLUMN ` + column); e != nil {
				l.close()
				return nil, e
			}
		}
	}
	var sourceColumn int
	if err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('inbox') WHERE name='source_seq'`).Scan(&sourceColumn); err != nil {
		l.close()
		return nil, err
	}
	if sourceColumn == 0 {
		if _, err = db.Exec(`ALTER TABLE inbox ADD COLUMN source_seq INTEGER NOT NULL DEFAULT 0`); err != nil {
			l.close()
			return nil, err
		}
	}
	var steeringColumn int
	if err = db.QueryRow(`SELECT count(*) FROM pragma_table_info('inbox') WHERE name='steer_root'`).Scan(&steeringColumn); err != nil {
		l.close()
		return nil, err
	}
	if steeringColumn == 0 {
		if _, err = db.Exec(`ALTER TABLE inbox ADD COLUMN steer_root INTEGER NOT NULL DEFAULT 0`); err != nil {
			l.close()
			return nil, err
		}
	}
	if _, err = db.Exec(`CREATE INDEX IF NOT EXISTS inbox_steer_root ON inbox(steer_root)`); err != nil {
		l.close()
		return nil, err
	}
	for _, column := range [][2]string{{"aliases", "seen_ts TEXT NOT NULL DEFAULT ''"}, {"routes", "reply_only INTEGER NOT NULL DEFAULT 0"}, {"inbox", "recover INTEGER NOT NULL DEFAULT 0"}, {"routes", "resident_epoch INTEGER NOT NULL DEFAULT 0"}, {"inbox", "resident_epoch INTEGER NOT NULL DEFAULT 0"}} {
		var found int
		if err = db.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name=?`, column[0], strings.Fields(column[1])[0]).Scan(&found); err != nil {
			l.close()
			return nil, err
		}
		if found == 0 {
			if _, err = db.Exec(`ALTER TABLE ` + column[0] + ` ADD COLUMN ` + column[1]); err != nil {
				l.close()
				return nil, err
			}
		}
	}
	// Inputs found running were stopped mid-run by the previous owner. recover=1 marks
	// them durably for reconcile, so an interrupted startup cannot lose them; rows
	// interrupted by an earlier open keep recover=0 and are never replayed.
	if _, err = db.Exec(`UPDATE inbox SET state='interrupted',recover=1,error='Host restarted during execution; not replayed' WHERE state='running'`); err != nil {
		l.close()
		return nil, err
	}
	if _, err = db.Exec(`UPDATE outbox SET state='cancelled',error='Draft placeholders disabled' WHERE operation='stream_start' AND state IN ('pending','claimed')`); err != nil {
		l.close()
		return nil, err
	}
	tx, e := db.Begin()
	if e != nil {
		l.close()
		return nil, e
	}
	if e = enqueueStreamAborts(context.Background(), tx); e != nil {
		tx.Rollback()
		l.close()
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		l.close()
		return nil, e
	}
	if err = os.Chmod(path, 0600); err != nil {
		l.close()
		return nil, err
	}
	return l, nil
}
func (l *ledger) inputID(seq int64) string { return "slack:" + l.id + ":" + strconv.FormatInt(seq, 10) }

// peer reports whether a queued event came from an allowed peer agent rather
// than the owner; the engine records the row's sender from it.
func (s *Service) peer(e inbound) bool { return e.User != "" && e.User != s.cfg.OwnerUserID }
func (l *ledger) close() error {
	err := l.db.Close()
	e := l.lock.Close()
	if err != nil {
		return err
	}
	return e
}
func aliasKey(e inbound) string { return e.Workspace + "/" + e.Channel + "/" + e.Thread }

// threadKey is the alias key of the thread e belongs to; a top-level message starts its own thread.
func threadKey(e inbound) string {
	if e.Thread == "" {
		e.Thread = e.TS
	}
	return aliasKey(e)
}
func (l *ledger) accept(ctx context.Context, e inbound, resident residentState) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	if e.EventID == "" {
		return false, errors.New("missing event identity")
	}
	if (e.Kind == "command" || e.Kind == "stop") && !residentMessage(e) {
		// Controls already use Fields; persist that same grammar for steering fences.
		e.Text = strings.Join(strings.Fields(e.Text), " ")
	}
	res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO receipts(id) VALUES(?)`, e.Workspace+"/"+e.EventID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return false, tx.Commit()
	}
	physical := e.Workspace + "/" + e.Channel + "/" + e.TS
	if e.Kind != "message" && e.Kind != "mention" {
		physical = e.Workspace + "/" + e.EventID
	}
	if e.Kind == "message" || e.Kind == "mention" {
		if err = attachLate(ctx, tx, physical, e.Files); err != nil {
			return false, err
		}
	}
	mention := e.Kind == "mention"
	var previous, previousState, previousKind string
	var previousEpoch int64
	scanErr := tx.QueryRowContext(ctx, `SELECT body,state,kind,resident_epoch FROM inbox WHERE physical=?`, physical).Scan(&previous, &previousState, &previousKind, &previousEpoch)
	if scanErr == nil {
		var prior inbound
		if json.Unmarshal([]byte(previous), &prior) == nil {
			if prior.Kind == "mention" {
				e.Kind = "mention"
			}
			seen := map[string]bool{}
			for _, f := range e.Files {
				seen[f.ID] = true
			}
			for _, f := range prior.Files {
				if !seen[f.ID] {
					e.Files = append(e.Files, f)
				}
			}
		}
	} else if !errors.Is(scanErr, sql.ErrNoRows) {
		return false, scanErr
	}
	// The audience is decided once, when the input is first admitted, so Off/On or a
	// replay cannot switch it. Only a real app_mention upgrades its plain message twin,
	// and only while that message is unaddressed: ignored, or pending without a Resident
	// stamp outside a DM. A stamped or mention row is never revived or decided again.
	var epoch int64
	var routeID string
	upgrade := scanErr == nil && mention && previousKind == "message" && previousEpoch == 0 && (previousState == "ignored" || (previousState == "pending" && !e.Direct))
	if scanErr != nil || upgrade {
		if epoch, routeID, err = residentAdmitTx(ctx, tx, e, resident); err != nil {
			return false, err
		}
	}
	body, err := json.Marshal(e)
	if err != nil {
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO inbox(physical,body,kind,channel,thread,resident_epoch,route_id) VALUES(?1,?2,?3,?4,?5,?6,?7)
 ON CONFLICT(physical) DO UPDATE SET body=CASE WHEN inbox.state='pending' OR ?8 THEN excluded.body ELSE inbox.body END,
 resident_epoch=CASE WHEN ?8 THEN excluded.resident_epoch ELSE inbox.resident_epoch END,
 route_id=CASE WHEN ?8 THEN excluded.route_id ELSE inbox.route_id END,
 kind=CASE WHEN ?8 OR (?9 AND inbox.state='pending') THEN 'mention' ELSE inbox.kind END,
 state=CASE WHEN ?8 THEN 'pending' ELSE inbox.state END`, physical, string(body), e.Kind, e.Channel, e.Thread, epoch, routeID, upgrade, mention)
	if err != nil {
		return false, err
	}
	if e.Kind == "stop" {
		var r route
		var lookupErr error
		args := strings.Fields(e.Text)
		if e.Text == "" {
			lookupErr = tx.QueryRowContext(ctx, `SELECT r.id,r.conversation,r.channel,r.thread,r.resident_epoch FROM aliases a JOIN routes r ON r.id=a.route_id WHERE a.key=?`, aliasKey(e)).Scan(&r.ID, &r.Conversation, &r.Channel, &r.Thread, &r.ResidentEpoch)
		} else if len(args) == 2 && args[0] == "stop" {
			lookupErr = tx.QueryRowContext(ctx, `SELECT id,conversation,channel,thread,resident_epoch FROM routes WHERE id=?`, args[1]).Scan(&r.ID, &r.Conversation, &r.Channel, &r.Thread, &r.ResidentEpoch)
		} else {
			lookupErr = sql.ErrNoRows
		}
		if lookupErr == nil && !resident.stale(r) {
			var seq int64
			if err = tx.QueryRowContext(ctx, `SELECT seq FROM inbox WHERE physical=?`, physical).Scan(&seq); err != nil {
				return false, err
			}
			if err = cancelRouteTx(ctx, tx, r, e.Workspace, seq); err != nil {
				return false, err
			}
		} else if !errors.Is(lookupErr, sql.ErrNoRows) {
			return false, lookupErr
		}
	}
	return true, tx.Commit()
}
func (l *ledger) next(ctx context.Context, controls bool) (queued, error) {
	var q queued
	var body string
	op := "NOT IN"
	if controls {
		op = "IN"
	}
	err := l.db.QueryRowContext(ctx, `SELECT seq,body,resident_epoch,route_id FROM inbox WHERE state='pending' AND (source_seq=0 OR EXISTS(SELECT 1 FROM inbox source WHERE source.seq=inbox.source_seq AND source.state NOT IN ('pending','running'))) AND kind `+op+` ('command','stop') ORDER BY seq LIMIT 1`).Scan(&q.Seq, &body, &q.ResidentEpoch, &q.RouteID)
	if err == nil {
		q.Body = body
		err = json.Unmarshal([]byte(body), &q.Event)
	}
	return q, err
}
func (l *ledger) byAlias(ctx context.Context, key string) (route, error) {
	var r route
	err := l.db.QueryRowContext(ctx, `SELECT r.id,r.conversation,r.channel,r.thread,r.reply_only,r.resident_epoch FROM aliases a JOIN routes r ON r.id=a.route_id WHERE a.key=?`, key).Scan(&r.ID, &r.Conversation, &r.Channel, &r.Thread, &r.ReplyOnly, &r.ResidentEpoch)
	return r, err
}
func (l *ledger) byID(ctx context.Context, id string) (route, error) {
	var r route
	err := l.db.QueryRowContext(ctx, `SELECT id,conversation,channel,thread,reply_only,resident_epoch FROM routes WHERE id=?`, id).Scan(&r.ID, &r.Conversation, &r.Channel, &r.Thread, &r.ReplyOnly, &r.ResidentEpoch)
	return r, err
}
func (l *ledger) bind(ctx context.Context, key string, r route) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO routes(id,conversation,channel,thread,reply_only,resident_epoch) VALUES(?,?,?,?,?,?)`, r.ID, r.Conversation, r.Channel, r.Thread, r.ReplyOnly, r.ResidentEpoch)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT OR IGNORE INTO aliases(key,route_id) VALUES(?,?)`, key, r.ID)
	if err != nil {
		return err
	}
	return tx.Commit()
}
func (l *ledger) claim(ctx context.Context, q queued, r route) (bool, error) {
	res, err := l.db.ExecContext(ctx, `UPDATE inbox SET state='running',route_id=?,steer_root=seq WHERE seq=? AND state='pending' AND body=?`, r.ID, q.Seq, q.Body)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func (l *ledger) ignore(ctx context.Context, q queued) error {
	_, err := l.db.ExecContext(ctx, `UPDATE inbox SET state='ignored' WHERE seq=? AND state='pending' AND body=?`, q.Seq, q.Body)
	return err
}
func splitText(s string) []string {
	if parts := SplitMarkdown(s); len(parts) > 0 {
		return parts
	}
	return []string{"(No text returned.)"}
}
func (l *ledger) finish(ctx context.Context, q queued, text string, running bool) error {
	terminal := "done"
	if q.Failed {
		terminal = "failed"
	}
	return l.finishParts(ctx, q, terminal, splitText(text), running)
}

// finishParts moves the input and its steered inputs to terminal and queues parts.
// A done input without parts is answered silently, so it is marked seen at once.
func (l *ledger) finishParts(ctx context.Context, q queued, terminal string, parts []string, running bool) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	expected := "pending"
	if running {
		expected = "running"
	}
	if q.Recovered {
		expected = "interrupted"
	}
	res, err := tx.ExecContext(ctx, `UPDATE inbox SET state=? WHERE seq=? AND state=?`, terminal, q.Seq, expected)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return tx.Commit()
	}
	if running {
		if _, err = tx.ExecContext(ctx, `UPDATE inbox SET state=? WHERE steer_root=? AND seq!=? AND state=?`, terminal, q.Seq, q.Seq, expected); err != nil {
			return err
		}
	}
	thread := q.Event.Thread
	if thread == "" && q.Event.Kind != "command" {
		thread = q.Event.TS
	}
	if q.Event.NewConversation != "" {
		thread = ""
	}
	user := ""
	if strings.HasPrefix(q.Event.EventID, "slash/") && q.Event.NewConversation == "" {
		user = q.Event.User
	}
	if terminal == "done" && len(parts) == 0 {
		inputs, err := inputsOf(ctx, tx, runInputsSQL, q.Seq)
		if err != nil {
			return err
		}
		for _, e := range inputs {
			if _, err = tx.ExecContext(ctx, markSeenSQL, e.TS, threadKey(e)); err != nil {
				return err
			}
		}
	}
	for part, text := range parts {
		// Model answers use markdown_text; control replies keep plain text.
		_, err = tx.ExecContext(ctx, `INSERT INTO outbox(id,inbox_seq,part,channel,thread,text,user_id,new_conversation,new_route_id,new_alias,operation,markdown) VALUES(?,?,?,?,?,?,?,?,?,?,'post',?)`, newID(), q.Seq, part, q.Event.Channel, thread, text, user, q.Event.NewConversation, q.Event.NewRouteID, q.Event.NewAlias, running)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// runInputsSQL selects the done inputs of the run rooted at ?1 by key: the root and
// every input steered into it (claim sets steer_root=seq on the root too).
const runInputsSQL = `SELECT body FROM inbox WHERE seq=?1 AND state='done' UNION ALL SELECT body FROM inbox WHERE steer_root=?1 AND seq!=?1 AND state='done'`

func cancelRouteTx(ctx context.Context, tx *sql.Tx, r route, workspace string, through int64) error {
	_, err := tx.ExecContext(ctx, `UPDATE inbox SET state='cancelled' WHERE seq<=? AND (state IN ('pending','running') OR (state='done' AND EXISTS(SELECT 1 FROM outbox o WHERE o.inbox_seq=inbox.seq AND o.state IN ('pending','claimed','sending') AND o.operation!='stream_start'))) AND kind IN ('message','mention','attachment_update') AND (route_id=? OR (resident_epoch=0 AND channel=? AND (EXISTS (SELECT 1 FROM aliases a WHERE a.route_id=? AND a.key=? || inbox.thread) OR (json_extract(inbox.body,'$.direct')=1 AND NOT EXISTS(SELECT 1 FROM aliases a WHERE a.key=? || inbox.thread) AND EXISTS(SELECT 1 FROM aliases a WHERE a.route_id=? AND a.key=?)))))`, through, r.ID, r.Channel, r.ID, workspace+"/"+r.Channel+"/", workspace+"/"+r.Channel+"/", r.ID, workspace+"/"+r.Channel+"/")
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE outbox SET state='cancelled',error='Cancelled before dispatch' WHERE inbox_seq IN (SELECT seq FROM inbox WHERE state='cancelled' AND kind IN ('message','mention','attachment_update') AND seq<=?) AND state IN ('pending','claimed')`, through)
	if err != nil {
		return err
	}
	return enqueueStreamAborts(ctx, tx)
}
func (l *ledger) cancelRoute(ctx context.Context, r route, workspace string, through int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = cancelRouteTx(ctx, tx, r, workspace, through); err != nil {
		return err
	}
	return tx.Commit()
}
func (l *ledger) beginSend(ctx context.Context, id string) (bool, error) {
	res, err := l.db.ExecContext(ctx, `UPDATE outbox SET state='sending' WHERE id=? AND state='claimed'`, id)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}
func (l *ledger) outgoing(ctx context.Context) (delivery, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var d delivery
	err := l.db.QueryRowContext(ctx, `SELECT o.id,o.channel,o.thread,o.text,o.user_id,o.file_path,o.operation,o.stream_ts,coalesce(o.inbox_seq,0),o.markdown FROM outbox o WHERE o.state='pending' AND o.next_try<=unixepoch() AND NOT EXISTS (SELECT 1 FROM outbox older WHERE older.channel=o.channel AND older.rowid<o.rowid AND older.state IN ('pending','claimed','sending')) ORDER BY o.rowid LIMIT 1`).Scan(&d.ID, &d.Channel, &d.Thread, &d.Text, &d.User, &d.FilePath, &d.Operation, &d.StreamTS, &d.InboxSeq, &d.Markdown)
	if err != nil {
		return d, err
	}
	_, err = l.db.ExecContext(ctx, `UPDATE outbox SET state='claimed' WHERE id=? AND state='pending'`, d.ID)
	return d, err
}
func (l *ledger) delivered(ctx context.Context, id, state, ts, why string, after int) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if state == "accepted" {
		var conv, routeID, key, channel string
		if err = tx.QueryRowContext(ctx, `SELECT new_conversation,new_route_id,new_alias,channel FROM outbox WHERE id=?`, id).Scan(&conv, &routeID, &key, &channel); err != nil {
			return err
		}
		resident := false
		if conv != "" {
			if resident, err = residentAnchored(ctx, tx, id, conv, routeID, channel, ts); err != nil {
				return err
			}
		}
		if conv != "" && !resident {
			_, err = tx.ExecContext(ctx, `INSERT INTO routes(id,conversation,channel,thread) VALUES(?,?,?,?)`, routeID, conv, channel, ts)
			if err != nil {
				return err
			}
			workspace := strings.SplitN(key, "/", 2)[0]
			_, err = tx.ExecContext(ctx, `INSERT INTO aliases(key,route_id) VALUES(?,?)`, workspace+"/"+channel+"/"+ts, routeID)
			if err != nil {
				return err
			}
			if strings.HasSuffix(key, "/") {
				_, err = tx.ExecContext(ctx, `INSERT INTO aliases(key,route_id) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET route_id=excluded.route_id`, key, routeID)
				if err != nil {
					return err
				}
			}
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE outbox SET state=?,message_ts=?,error=?,next_try=unixepoch()+? WHERE id=?`, state, ts, why, after, id)
	if err != nil {
		return err
	}
	if state == "accepted" {
		if err = markAnswered(ctx, tx, id); err != nil {
			return err
		}
	}
	if err = enqueueStreamAborts(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
func (l *ledger) counts(ctx context.Context) (string, error) {
	rows, err := l.db.QueryContext(ctx, `SELECT 'inbox',state,count(*) FROM inbox GROUP BY state UNION ALL SELECT 'outbox',state,count(*) FROM outbox GROUP BY state`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var kind, state string
		var n int
		if err := rows.Scan(&kind, &state, &n); err != nil {
			return "", err
		}
		parts = append(parts, fmt.Sprintf("%s %s=%d", kind, state, n))
	}
	return strings.Join(parts, ", "), rows.Err()
}

// inputsOf decodes the inbox bodies a query selects.
func inputsOf(ctx context.Context, q interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, query string, args ...any) ([]inbound, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var inputs []inbound
	for rows.Next() {
		var body string
		var e inbound
		if err = rows.Scan(&body); err != nil {
			return nil, err
		}
		if err = json.Unmarshal([]byte(body), &e); err != nil {
			return nil, err
		}
		inputs = append(inputs, e)
	}
	return inputs, rows.Err()
}

// given returns the newest ts before e in e's thread of an input the agent already has: its run
// is running, or done with its answer not yet delivered.
func (l *ledger) given(ctx context.Context, e inbound) (string, error) {
	inputs, err := inputsOf(ctx, l.db, `SELECT i.body FROM inbox i WHERE i.channel=? AND i.kind IN ('message','mention')
 AND (i.state='running' OR (i.state='done' AND EXISTS (SELECT 1 FROM outbox o WHERE o.inbox_seq=i.steer_root AND o.operation='post' AND o.state IN ('pending','claimed','sending'))))`, e.Channel)
	if err != nil {
		return "", err
	}
	var newest string
	for _, in := range inputs {
		if threadKey(in) == threadKey(e) && tsAfter(e.TS, in.TS) && tsAfter(in.TS, newest) {
			newest = in.TS
		}
	}
	return newest, nil
}

// postedBy returns the conversation that posted ts in channel through slack.post, or "".
func (l *ledger) postedBy(ctx context.Context, channel, ts string) (string, error) {
	var conversation string
	err := l.db.QueryRowContext(ctx, `SELECT conversation FROM posts WHERE channel=? AND ts=?`, channel, ts).Scan(&conversation)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return conversation, err
}

// seen returns the newest Slack ts Stead has seen in the thread bound to key.
func (l *ledger) seen(ctx context.Context, key string) (string, error) {
	var ts string
	err := l.db.QueryRowContext(ctx, `SELECT seen_ts FROM aliases WHERE key=?`, key).Scan(&ts)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return ts, err
}

// markSeenSQL advances seen_ts of an existing alias; it never moves backwards.
const markSeenSQL = `UPDATE aliases SET seen_ts=?1 WHERE key=?2 AND (length(?1)>length(seen_ts) OR (length(?1)=length(seen_ts) AND ?1>seen_ts))`

func (l *ledger) markSeen(ctx context.Context, key, ts string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err := l.db.ExecContext(ctx, markSeenSQL, ts, key)
	return err
}

// markAnswered marks the inputs of a successful run as seen in their threads once every part
// of its answer, which includes the accepted outbox row id, is accepted. Failed and cancelled
// runs and deliveries without an input leave the marks unchanged.
func markAnswered(ctx context.Context, tx *sql.Tx, id string) error {
	inputs, err := inputsOf(ctx, tx, `SELECT i.body FROM outbox o JOIN inbox i ON i.steer_root=o.inbox_seq WHERE o.id=? AND i.state='done'
 AND NOT EXISTS (SELECT 1 FROM outbox p WHERE p.inbox_seq=o.inbox_seq AND p.operation='post' AND p.state!='accepted')`, id)
	if err != nil {
		return err
	}
	for _, e := range inputs {
		if _, err = tx.ExecContext(ctx, markSeenSQL, e.TS, threadKey(e)); err != nil {
			return err
		}
	}
	return nil
}
