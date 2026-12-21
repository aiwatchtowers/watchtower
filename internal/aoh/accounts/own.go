package accounts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ownSources lists every account table and its source, in Verify's terms.
var ownSources = []struct{ source, table string }{
	{"slack", "slack_accounts"},
	{"google", "google_accounts"},
	{"imap", "email_accounts"},
	{"jira", "jira_accounts"},
	{"linear", "linear_accounts"},
	{"calendar", "calendar_accounts"},
}

// VerifyOwn maps every account this host holds (Verify with the row's
// own identity) and returns how many it mapped. The primary calls it at
// link and before each seed (Task 17): its own accounts are the ones the
// journal's rows name, and Pack keeps a row unpacked until its account has
// a key (T22: without it the seed would never ship). An account with no
// identity in its row (ErrNoIdentity), a removed one (ErrAccountGone) or
// one gone meanwhile (ErrNoAccount) is skipped: its rows wait as before. A
// table the file lacks is skipped. Each account is its own transaction
// (Verify), so a failure part-way keeps the accounts mapped before it and
// the next call maps the rest.
func VerifyOwn(ctx context.Context, db *sql.DB) (int, error) {
	n := 0
	for _, s := range ownSources {
		ids, err := ownIDs(ctx, db, s.table)
		if err != nil {
			return n, err
		}
		for _, id := range ids {
			identity, err := ownIdentity(ctx, db, s.source, id)
			if err == nil {
				err = Verify(ctx, db, s.source, id, identity)
			}
			switch {
			case errors.Is(err, ErrNoIdentity), errors.Is(err, ErrAccountGone), errors.Is(err, ErrNoAccount):
				continue
			case err != nil:
				return n, err
			}
			n++
		}
	}
	return n, nil
}

func ownIDs(ctx context.Context, db *sql.DB, table string) ([]int64, error) {
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table).Scan(&exists); err != nil {
		return nil, fmt.Errorf("aoh accounts: listing %s: %w", table, err)
	}
	if exists == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM `+table+` ORDER BY id`) //nolint:gosec // G202: a fixed table name
	if err != nil {
		return nil, fmt.Errorf("aoh accounts: listing %s: %w", table, err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("aoh accounts: listing %s: %w", table, err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ownIdentity is the identity Verify checks, read from the row itself:
// the account key without its "<source>:". An ICS feed's URL is not in
// its row (ErrNoIdentity): its sign-in verifies it.
func ownIdentity(ctx context.Context, db *sql.DB, source string, id int64) (string, error) {
	key, err := accountKey(ctx, db, source, id)
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(key, source+":"), nil
}
