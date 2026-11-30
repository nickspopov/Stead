package tasks

import (
	"context"
	"database/sql"
	"time"
)

// providerFailureLimit is the streak at which agents.send to a child is rejected.
// Only failures within providerFailureWindow count, so an idle child recovers
// after a provider outage without a successful run.
const (
	providerFailureLimit  = 2
	providerFailureWindow = 15 * time.Minute
)

// providerFailures counts the conversation's recent model runs that failed on
// the provider bridge ("provider ..." errors from internal/provider) since its
// last completed run. Other failures neither count nor reset the streak.
func providerFailures(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, conversation string) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM work WHERE conversation_id=? AND kind IN ('engine','a2a') AND status='failed' AND error LIKE 'provider %' AND finished_ns>=? AND finished_ns>(SELECT COALESCE(MAX(finished_ns),0) FROM work WHERE conversation_id=? AND kind IN ('engine','a2a') AND status='completed')`, conversation, time.Now().Add(-providerFailureWindow).UnixNano(), conversation).Scan(&n)
	return n, err
}
