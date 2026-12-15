package host

import (
	"context"
	"database/sql"
	"strconv"
	"strings"

	"github.com/nickspopov/stead/internal/localapi"
)

// ChatReceipts joins only outbound decisions on this page to this profile's
// transport. A missing or replaced ledger cannot prove that a send failed.
func (h *Host) ChatReceipts(ctx context.Context, page *localapi.ChatPage) error {
	var tx *sql.Tx
	var prefix string
	for i := range page.Items {
		item := &page.Items[i]
		if item.Audience != "slack" || item.Kind == "input" {
			continue
		}
		item.Delivery = "unknown"
		if tx == nil {
			db, err := h.slackLedger()
			if err != nil {
				return err
			}
			if db == nil {
				continue
			}
			tx, err = db.BeginTx(ctx, nil)
			if err != nil {
				return err
			}
			defer tx.Rollback()
			var ledger string
			if err = tx.QueryRowContext(ctx, "SELECT value FROM transport_metadata WHERE key='ledger_id'").Scan(&ledger); err != nil {
				return err
			}
			prefix = "slack:" + ledger + ":"
		}
		raw, ok := strings.CutPrefix(item.InputKey, prefix)
		if !ok {
			continue
		}
		seq, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seq <= 0 {
			continue
		}
		var rows *sql.Rows
		if item.Kind == "final" {
			rows, err = tx.QueryContext(ctx, `SELECT state FROM outbox WHERE inbox_seq=? AND operation='post'`, seq)
		} else if item.ActionID != "" {
			key := "resident/" + item.ActionID + "/"
			rows, err = tx.QueryContext(ctx, `SELECT state FROM outbox WHERE dedup_key>=? AND dedup_key<?`, key, key+"\xff")
		} else {
			continue
		}
		if err != nil {
			return err
		}
		item.Delivery, err = receiptState(rows)
		if err != nil {
			return err
		}
	}
	return nil
}

// Partial acceptance is not evidence that the whole reply was delivered,
// nor is it safe to retry the whole reply after a partial rejection.
func receiptState(rows *sql.Rows) (string, error) {
	defer rows.Close()
	states := map[string]bool{}
	for rows.Next() {
		var state string
		if err := rows.Scan(&state); err != nil {
			return "", err
		}
		switch state {
		case "accepted":
			states["delivered"] = true
		case "pending", "claimed":
			states["queued"] = true
		case "sending", "cancelled", "rejected":
			states[state] = true
		default:
			states["unknown"] = true
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if len(states) == 0 {
		return "not_queued", nil
	}
	if states["unknown"] || len(states) > 1 && (states["cancelled"] || states["rejected"]) {
		return "unknown", nil
	}
	for _, s := range []string{"sending", "queued", "cancelled", "rejected", "delivered"} {
		if states[s] {
			return s, nil
		}
	}
	return "unknown", nil
}
