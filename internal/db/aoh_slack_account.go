package db

import (
	"context"
	"database/sql"
)

// SlackAccountVia is GetSlackAccount read through q, for a caller holding its
// own transaction (the always-on hub's account map, internal/aoh/accounts,
// forms an account's key from its team and signed-in user). A per-account
// read: it never resolves the workspace owner (OWNER-01). A missing row
// returns an error wrapping sql.ErrNoRows.
func SlackAccountVia(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, id int64) (SlackAccount, error) {
	return scanSlackAccount(q.QueryRowContext(ctx, `SELECT `+slackAccountColumns+` FROM slack_accounts WHERE id = ?`, id))
}
