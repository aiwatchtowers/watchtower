package db

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Account access facts (board #601, migration 00148): access_ok_at is the
// last confirmed authenticated call, revoked_at the moment status turned
// revoked. Both feed the purge scheduler (internal/purge).
//
// Writers of access_ok_at: this host's own syncs (the Set*AccountAuthState
// ok write, MarkAccountAccessOK: SQLite's now) and, on a host with an
// always-on hub link, the peer's access stamp (ApplyPeerAccessStamp, the
// host runner). Each only moves it forward in time, so a race between them
// leaves the later time.

// ErrUnknownAccountSource is returned when the source names no account table with access
// facts (slack, google, jira, linear).
var ErrUnknownAccountSource = errors.New("unknown account source")

// accountTables maps a purge source to its account table. The table name is
// only ever taken from this fixed map, never built from input.
var accountTables = map[string]string{
	"slack":  "slack_accounts",
	"google": "google_accounts",
	"jira":   "jira_accounts",
	"linear": "linear_accounts",
}

// accountTable returns the account table of source, or an error for an
// unknown source.
func accountTable(source string) (string, error) {
	t, ok := accountTables[source]
	if !ok {
		return "", fmt.Errorf("%w %q", ErrUnknownAccountSource, source)
	}
	return t, nil
}

// nowSQL is the RFC 3339 UTC "now" every account clock is written with.
const nowSQL = `strftime('%Y-%m-%dT%H:%M:%SZ', 'now')`

// authStateSetSQL is the SET list every Set*AccountAuthState writer shares
// (?1 = status, ?2 = error text): revoked stamps revoked_at once and keeps it
// on a repeat — unless access was confirmed after it (a clean Jira/Linear
// pass stamps access_ok_at only), which makes this a new revocation —, ok
// clears it and stamps access_ok_at, error keeps both. Both columns are
// fixed-width RFC 3339 UTC, so text order is time order.
const authStateSetSQL = `status = ?1, error = ?2,
	revoked_at = CASE WHEN ?1 = 'revoked' THEN CASE WHEN revoked_at = '' OR access_ok_at > revoked_at THEN ` + nowSQL + ` ELSE revoked_at END
	                  WHEN ?1 = 'ok' THEN '' ELSE revoked_at END,
	access_ok_at = CASE WHEN ?1 = 'ok' THEN ` + nowSQL + ` ELSE access_ok_at END`

// authStateWhereSQL (?3 = id) refuses every write over a purged row except
// ok: a purged account stays purged until a later login proves access again
// (PURGE-01).
const authStateWhereSQL = ` WHERE id = ?3 AND (status != 'purged' OR ?1 = 'ok')`

// reenableOnLoginSQL re-enables a purged row on the ok that revives it. In a
// SET list, status still reads the pre-update value.
const reenableOnLoginSQL = `, enabled = CASE WHEN status = 'purged' THEN 1 ELSE enabled END`

// authStateExtraSet is each purge source's tail of the Set*AccountAuthState
// SET list (a constant SQL fragment): Slack, Jira and Linear re-enable a
// purged row on ok, Google stamps updated_at.
var authStateExtraSet = map[string]string{
	"slack":  reenableOnLoginSQL,
	"google": `, updated_at = ` + nowSQL,
	"jira":   reenableOnLoginSQL,
	"linear": reenableOnLoginSQL,
}

// ErrLoginDuringPurge is SetAccountLoginOK's refusal: the account's purge is
// running, or one started at or after the login's check.
var ErrLoginDuringPurge = errors.New("the account's purge is running or ran since the login's check")

// loginPurgeBlocksSQL matches the account_purges rows that refuse a login
// (?3 = account id, ?4 = source, ?5 = the login's first check, "" for none):
// a running purge, or one done or failed that started at or after ?5 (a
// same-second tie refuses). started_at and the check are both nowSQL text.
const loginPurgeBlocksSQL = `SELECT 1 FROM account_purges WHERE source = ?4 AND account_id = ?3
	AND (state = 'running' OR (?5 != '' AND state IN ('done', 'failed') AND started_at >= ?5))`

// LoginPurgeCheck is a login's purge check: whether a purge refuses it —
// running, or (since not "") started at or after since, this login's
// earlier check — and the database's clock at the check (RFC 3339 UTC,
// second precision, as account_purges.started_at), for SetAccountLoginOK.
func (db *DB) LoginPurgeCheck(source string, accountID int64, since string) (refused bool, checkedAt string, err error) {
	// ?1 and ?2 are unused here: loginPurgeBlocksSQL shares
	// SetAccountLoginOK's numbering.
	if err := db.QueryRow(`SELECT EXISTS(`+loginPurgeBlocksSQL+`), `+nowSQL,
		nil, nil, accountID, source, since).Scan(&refused, &checkedAt); err != nil {
		return false, "", fmt.Errorf("reading %s account %d purge: %w", source, accountID, err)
	}
	return refused, checkedAt, nil
}

// SetAccountLoginOK is a login's Set*AccountAuthState(id, "ok", "") that, in
// the same statement, also requires no purge of the account that is running
// or started at or after checkedAt — the login's first LoginPurgeCheck (a
// tie refuses); "" (a new row, no check before) asks only for none running
// (PURGE-02, #2521). SQLite serialises it with StartAccountPurge: when the
// start ran first this write is refused with ErrLoginDuringPurge, also when
// that purge already finished; when this ran first, its access_ok_at (and
// status ok) makes the start's own re-check refuse. A purge that started
// before the check, done or failed, does not refuse it: a Re-login after a
// purge revives the account. Only logins use it — a sync's ok during a
// running purge stays possible (FinishAccountPurge keeps an account whose
// access came back). A missing row is an error.
func (db *DB) SetAccountLoginOK(source string, id int64, checkedAt string) error {
	return db.setLoginOK(source, id, checkedAt, "")
}

// SetGoogleAccountLoginOK is SetAccountLoginOK for a Google login that also
// records its connection — the address and the granted services, as
// UpdateGoogleAccountConnection does — in the same statement: a refused
// login writes none of it, a written one all of it (#2521). The automatic
// label is filled after, best effort.
func (db *DB) SetGoogleAccountLoginOK(id int64, checkedAt, email string, calendarEnabled, gmailEnabled bool) error {
	if err := db.setLoginOK("google", id, checkedAt, `, email = ?6, calendar_enabled = ?7, gmail_enabled = ?8`,
		email, calendarEnabled, gmailEnabled); err != nil {
		return err
	}
	db.fillAccountLabelBestEffort("google_accounts", id, MailAccountLabel(email, ""))
	return nil
}

// setLoginOK is SetAccountLoginOK with extraSet, a constant SQL fragment
// appended to the SET list whose parameters (?6 on) are extraArgs.
func (db *DB) setLoginOK(source string, id int64, checkedAt, extraSet string, extraArgs ...any) error {
	table, err := accountTable(source)
	if err != nil {
		return err
	}
	args := append([]any{"ok", "", id, source, checkedAt}, extraArgs...)
	res, err := db.Exec(`UPDATE `+table+` SET `+authStateSetSQL+authStateExtraSet[source]+extraSet+authStateWhereSQL+`
		AND NOT EXISTS (`+loginPurgeBlocksSQL+`)`, args...)
	if err != nil {
		return fmt.Errorf("setting %s account %d ok: %w", source, id, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	// authStateWhereSQL never refuses ok, so on an existing row only the
	// purge clause can have.
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id = ?)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("setting %s account %d ok: %w", source, id, err)
	}
	if exists {
		return fmt.Errorf("setting %s account %d ok: %w", source, id, ErrLoginDuringPurge)
	}
	return fmt.Errorf("setting auth state: no %s row %d", table, id)
}

// setAccountAuthState runs one auth-state UPDATE on table. extraSet is a
// constant SQL fragment appended to the SET list. A write refused because the
// row is purged returns nil; a missing row is an error.
func (db *DB) setAccountAuthState(table, extraSet string, id int64, status, errMsg string) error {
	res, err := db.Exec(`UPDATE `+table+` SET `+authStateSetSQL+extraSet+authStateWhereSQL, status, errMsg, id)
	if err != nil {
		return fmt.Errorf("setting auth state for %s row %d: %w", table, id, err)
	}
	if n, _ := res.RowsAffected(); n > 0 {
		return nil
	}
	var exists bool
	if err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+table+` WHERE id = ?)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("setting auth state: checking %s row %d: %w", table, id, err)
	}
	if !exists {
		return fmt.Errorf("setting auth state: no %s row %d", table, id)
	}
	return nil // purged: the write is refused by design
}

// MarkAccountAccessOK stamps access_ok_at for one account without touching
// status — for sync passes that never write "ok" (Jira, Linear: a nil error
// is not proof of health, LINEAR-03) but did reach the source. A purged row
// is left alone; a missing row is not an error (the pass raced a delete).
func (db *DB) MarkAccountAccessOK(source string, id int64) error {
	table, err := accountTable(source)
	if err != nil {
		return err
	}
	if _, err := db.Exec(`UPDATE `+table+` SET access_ok_at = `+nowSQL+` WHERE id = ? AND status != 'purged'`, id); err != nil {
		return fmt.Errorf("marking %s account %d access ok: %w", source, id, err)
	}
	return nil
}

// ApplyPeerAccessStamp moves one account's access_ok_at forward to at, the
// other host's latest confirmed access to the same workspace account (AOH
// spec §6.1, P12; PURGE-01 amendment, ask #2445): the 30-day purge lease
// then counts the access of the host that holds the writer lease and syncs.
// One UPDATE, and it says whether the row moved. The stamp is normalised to
// the column's format (RFC 3339 UTC, seconds) and capped at this host's
// now. It never moves the clock back, and never writes:
//   - a purged or removed row (PURGE-01: only a login revives a purged
//     account; a removed one is the owner's choice);
//   - an account with a live local revocation (status revoked, or a
//     revoked_at not older than access_ok_at, which is how the scheduler
//     reads "still revoked", internal/purge): grants are per host, and
//     the peer's access must never cancel this host's revoke purge.
//
// A zero at is no evidence (false); a missing row is no error (a removal
// raced the apply); an unknown source is ErrUnknownAccountSource.
func ApplyPeerAccessStamp(ctx context.Context, q ContextQueryer, source string, id int64, at time.Time) (bool, error) {
	table, err := accountTable(source)
	if err != nil {
		return false, err
	}
	if at.IsZero() {
		return false, nil
	}
	stamp := at.UTC().Format("2006-01-02T15:04:05Z")
	// ?1 is the stamp capped at now: fixed-width UTC text, so text order
	// is time order (min and < below).
	res, err := q.ExecContext(ctx, `UPDATE `+table+` SET access_ok_at = min(?1, `+nowSQL+`)
		WHERE id = ?2 AND status NOT IN ('purged', 'removed', 'revoked')
		AND (revoked_at = '' OR revoked_at < access_ok_at)
		AND access_ok_at < min(?1, `+nowSQL+`)`, stamp, id)
	if err != nil {
		return false, fmt.Errorf("applying the peer's access stamp to %s account %d: %w", source, id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("applying the peer's access stamp to %s account %d: %w", source, id, err)
	}
	return n > 0, nil
}
