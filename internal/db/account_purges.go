package db

import (
	"context"
	"database/sql"
	"fmt"
)

// purgeQuerier is a *sql.DB or a *sql.Tx.
type purgeQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

// AccountPurge is one row of the account_purges ledger (migration 00148,
// board #601).
type AccountPurge struct {
	ID          int64
	Source      string // slack | google | jira | linear
	AccountID   int64
	Reason      string // revoked | lease
	ScheduledAt string
	DueAt       string // RFC 3339 UTC
	State       string // scheduled | running | done | cancelled
	StartedAt   string
	FinishedAt  string
	RowsDeleted int64
	Error       string
}

// PurgeAccount is one account as the purge scheduler sees it.
type PurgeAccount struct {
	Source     string
	ID         int64
	Label      string
	Status     string
	Enabled    bool
	AccessOKAt string
	RevokedAt  string
	// AuthKind is a Jira account's jira_accounts.auth_kind ("oauth",
	// "api_token"); '' for the other sources.
	AuthKind string
}

// listPurgeAccountsSQL reads every account of the four sources, every status
// (removed accounts take part in the lease, ask #477). The label falls back
// to the source's own name for the account.
const listPurgeAccountsSQL = `
SELECT 'slack', id, COALESCE(NULLIF(label, ''), NULLIF(team_name, ''), team_domain), status, enabled, access_ok_at, revoked_at, '' FROM slack_accounts
UNION ALL
SELECT 'google', id, COALESCE(NULLIF(label, ''), email), status, (gmail_enabled OR calendar_enabled), access_ok_at, revoked_at, '' FROM google_accounts
UNION ALL
SELECT 'jira', id, COALESCE(NULLIF(label, ''), NULLIF(site_name, ''), site_url), status, enabled, access_ok_at, revoked_at, auth_kind FROM jira_accounts
UNION ALL
SELECT 'linear', id, COALESCE(NULLIF(label, ''), NULLIF(org_name, ''), url_key), status, enabled, access_ok_at, revoked_at, '' FROM linear_accounts
ORDER BY 1, 2`

// ListPurgeAccounts returns every Slack, Google, Jira and Linear account with
// its access facts.
func (db *DB) ListPurgeAccounts() ([]PurgeAccount, error) {
	return listPurgeAccounts(context.Background(), db.DB)
}

func listPurgeAccounts(ctx context.Context, q purgeQuerier) ([]PurgeAccount, error) {
	rows, err := q.QueryContext(ctx, listPurgeAccountsSQL)
	if err != nil {
		return nil, fmt.Errorf("listing purge accounts: %w", err)
	}
	defer rows.Close()
	var out []PurgeAccount
	for rows.Next() {
		var a PurgeAccount
		if err := rows.Scan(&a.Source, &a.ID, &a.Label, &a.Status, &a.Enabled, &a.AccessOKAt, &a.RevokedAt, &a.AuthKind); err != nil {
			return nil, fmt.Errorf("scanning purge account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing purge accounts: %w", err)
	}
	return out, nil
}

// ScheduleAccountPurge inserts a scheduled row unless the account already has
// an open (scheduled or running) one; it reports whether a row was inserted.
func (db *DB) ScheduleAccountPurge(source string, accountID int64, reason, dueAt string) (bool, error) {
	res, err := db.Exec(`INSERT INTO account_purges (source, account_id, reason, due_at)
		VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING`, source, accountID, reason, dueAt)
	if err != nil {
		return false, fmt.Errorf("scheduling %s account %d purge: %w", source, accountID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("scheduling %s account %d purge: %w", source, accountID, err)
	}
	return n > 0, nil
}

// CancelAccountPurge cancels one scheduled row; a running, done or cancelled
// row is left alone. It reports whether the row was cancelled.
func (db *DB) CancelAccountPurge(id int64) (bool, error) {
	res, err := db.Exec(`UPDATE account_purges SET state = 'cancelled',
		finished_at = `+nowSQL+` WHERE id = ? AND state = 'scheduled'`, id)
	if err != nil {
		return false, fmt.Errorf("cancelling account purge %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("cancelling account purge %d: %w", id, err)
	}
	return n > 0, nil
}

// CancelScheduledAccountPurges cancels every scheduled row of one account
// (running rows always finish) and reports how many it cancelled. A Slack
// remove calls it (#1769): a lease row scheduled while the workspace was live
// keeps its old due date, which can give less than the 72 h notice the remove
// promises; with no open row the next pass schedules a fresh one.
func (db *DB) CancelScheduledAccountPurges(source string, accountID int64) (int64, error) {
	res, err := db.Exec(`UPDATE account_purges SET state = 'cancelled',
		finished_at = `+nowSQL+` WHERE source = ? AND account_id = ? AND state = 'scheduled'`, source, accountID)
	if err != nil {
		return 0, fmt.Errorf("cancelling %s account %d purges: %w", source, accountID, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("cancelling %s account %d purges: %w", source, accountID, err)
	}
	return n, nil
}

const accountPurgeColumns = `id, source, account_id, reason, scheduled_at, due_at, state,
	started_at, finished_at, rows_deleted, error`

// ListAccountPurges returns ledger rows newest first; openOnly keeps the
// scheduled and running ones.
func (db *DB) ListAccountPurges(openOnly bool) ([]AccountPurge, error) {
	return listAccountPurges(context.Background(), db.DB, openOnly)
}

func listAccountPurges(ctx context.Context, q purgeQuerier, openOnly bool) ([]AccountPurge, error) {
	query := `SELECT ` + accountPurgeColumns + ` FROM account_purges`
	if openOnly {
		query += ` WHERE state IN ('scheduled', 'running')`
	}
	query += ` ORDER BY id DESC`
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("listing account purges: %w", err)
	}
	defer rows.Close()
	var out []AccountPurge
	for rows.Next() {
		var p AccountPurge
		if err := rows.Scan(&p.ID, &p.Source, &p.AccountID, &p.Reason, &p.ScheduledAt, &p.DueAt, &p.State,
			&p.StartedAt, &p.FinishedAt, &p.RowsDeleted, &p.Error); err != nil {
			return nil, fmt.Errorf("scanning account purge: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing account purges: %w", err)
	}
	return out, nil
}

// PurgeSnapshot reads every account (ListPurgeAccounts) and the whole ledger
// (ListAccountPurges(false)) in one read-only transaction, so a decision on
// both — the purge hold — never sees a purge finished between its two reads
// (#2559).
func (db *DB) PurgeSnapshot(ctx context.Context) ([]PurgeAccount, []AccountPurge, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, nil, fmt.Errorf("reading the purge snapshot: %w", err)
	}
	defer func() { _ = tx.Rollback() }() // read only: nothing to commit
	accounts, err := listPurgeAccounts(ctx, tx)
	if err != nil {
		return nil, nil, err
	}
	ledger, err := listAccountPurges(ctx, tx, false)
	if err != nil {
		return nil, nil, err
	}
	return accounts, ledger, nil
}

// AccountPurgeRunning reports whether the account has a running purge. The
// login paths refuse to write credentials then: the purge would delete them
// when it finishes.
func (db *DB) AccountPurgeRunning(source string, accountID int64) (bool, error) {
	var running bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM account_purges
		WHERE source = ? AND account_id = ? AND state = 'running')`, source, accountID).Scan(&running); err != nil {
		return false, fmt.Errorf("reading %s account %d purge: %w", source, accountID, err)
	}
	return running, nil
}
