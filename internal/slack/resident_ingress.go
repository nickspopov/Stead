package slack

import (
	"context"
	"database/sql"
	"errors"

	"github.com/nickspopov/stead/internal/input"
)

// ResidentHandler reports the profile's Resident: its conversation ("" when there is
// none), the On epoch (0 unless On) and which owner input Slack routes to it.
type ResidentHandler interface {
	ResidentIngress(ctx context.Context) (conversation string, epoch int64, dm, mentions bool, err error)
}

type residentState struct {
	Conversation string
	Epoch        int64
	DM, Mentions bool
	// Owner is the owner's Slack user ID; only owner input is routed by policy.
	Owner string
}

const residentFencedNote = "Resident not on at the admitted epoch; not delivered or rerouted"

func (s *Service) resident(ctx context.Context) (residentState, error) {
	h, ok := s.handler.(ResidentHandler)
	if !ok {
		return residentState{Owner: s.cfg.OwnerUserID}, nil
	}
	r := residentState{Owner: s.cfg.OwnerUserID}
	var err error
	r.Conversation, r.Epoch, r.DM, r.Mentions, err = h.ResidentIngress(ctx)
	return r, err
}

// live reports whether r is a Resident route of the current On epoch.
func (st residentState) live(r route) bool {
	return r.ResidentEpoch > 0 && st.Epoch == r.ResidentEpoch && st.Conversation == r.Conversation
}

// stale reports a Resident route of an ended epoch; it routes nothing.
func (st residentState) stale(r route) bool { return r.ResidentEpoch > 0 && !st.live(r) }

func residentMessage(e inbound) bool {
	_, ok := residentBody(e.Text)
	return e.Kind == "command" && ok
}

// residentAdmitTx decides at receipt whether e is addressed to the Resident and, for
// a message, binds its route. Only owner input is routed by policy; a top-level owner
// DM overrides the ordinary DM root without touching its alias, while a thread that
// already has a live alias keeps it.
func residentAdmitTx(ctx context.Context, tx *sql.Tx, e inbound, st residentState) (int64, string, error) {
	if st.Epoch == 0 {
		return 0, "", nil
	}
	if e.Kind == "command" {
		if residentMessage(e) {
			return st.Epoch, "", nil
		}
		return 0, "", nil
	}
	if e.Kind != "message" && e.Kind != "mention" {
		return 0, "", nil
	}
	if e.Thread != "" {
		var r route
		err := tx.QueryRowContext(ctx, `SELECT r.id,r.conversation,r.resident_epoch FROM aliases a JOIN routes r ON r.id=a.route_id WHERE a.key=?`, aliasKey(e)).Scan(&r.ID, &r.Conversation, &r.ResidentEpoch)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return 0, "", err
		case st.live(r):
			return st.Epoch, r.ID, nil
		case r.ResidentEpoch == 0:
			return 0, "", nil
		default:
			if _, err = tx.ExecContext(ctx, `DELETE FROM aliases WHERE key=? AND route_id=?`, aliasKey(e), r.ID); err != nil {
				return 0, "", err
			}
		}
	}
	if e.User != st.Owner || !((e.Direct && st.DM) || (e.Kind == "mention" && st.Mentions)) {
		return 0, "", nil
	}
	thread := e.Thread
	if thread == "" {
		thread = e.TS
	}
	r := route{ID: newID(), Conversation: st.Conversation, Channel: e.Channel, Thread: thread, ReplyOnly: true, ResidentEpoch: st.Epoch}
	return st.Epoch, r.ID, bindResidentTx(ctx, tx, threadKey(e), r)
}

// bindResidentTx stores the reply-only Resident route r and binds key to it unless
// key has a live binding; a binding to a Resident route of another epoch is dropped.
func bindResidentTx(ctx context.Context, tx *sql.Tx, key string, r route) error {
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO routes(id,conversation,channel,thread,reply_only,resident_epoch) VALUES(?,?,?,?,1,?)`, r.ID, r.Conversation, r.Channel, r.Thread, r.ResidentEpoch); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM aliases WHERE key=? AND route_id IN (SELECT id FROM routes WHERE resident_epoch>0 AND resident_epoch!=?)`, key, r.ResidentEpoch); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO aliases(key,route_id) VALUES(?,?)`, key, r.ID)
	return err
}

// residentRoute returns the route of Resident input q while its admitted epoch is
// still On; ok=false means the input is fenced and must not run or be rerouted.
func (s *Service) residentRoute(ctx context.Context, q queued) (route, bool, error) {
	r, err := s.ledger.byID(ctx, q.RouteID)
	if errors.Is(err, sql.ErrNoRows) {
		return r, false, nil
	}
	if err != nil {
		return r, false, err
	}
	st, err := s.resident(ctx)
	return r, err == nil && r.ResidentEpoch == q.ResidentEpoch && st.live(r), err
}

// ordinaryAlias resolves key for ordinary input: Resident routes are invisible to it,
// and a binding to an ended Resident epoch is removed.
func (s *Service) ordinaryAlias(ctx context.Context, key string, st residentState) (route, error) {
	r, err := s.ledger.byAlias(ctx, key)
	if err != nil || r.ResidentEpoch == 0 {
		return r, err
	}
	if st.stale(r) {
		if _, err = s.ledger.db.ExecContext(ctx, `DELETE FROM aliases WHERE key=? AND route_id=?`, key, r.ID); err != nil {
			return r, err
		}
	}
	return route{}, sql.ErrNoRows
}

const staleResidentText = "This route belonged to the Resident in an earlier On period; nothing was changed."

func (s *Service) staleResident(ctx context.Context, r route) (bool, error) {
	if r.ResidentEpoch == 0 {
		return false, nil
	}
	st, err := s.resident(ctx)
	return err == nil && st.stale(r), err
}

func noSteering(context.Context, bool) ([]SteeringInput, error) { return nil, nil }

func residentInput(ctx context.Context, q queued) context.Context {
	if q.ResidentEpoch == 0 {
		return ctx
	}
	return input.WithResidentEpoch(ctx, q.ResidentEpoch)
}
