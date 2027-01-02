package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// GoogleAccount is one row of google_accounts — a connected Google account
// (Calendar and/or Gmail), the Google analog of EmailAccount/CalendarAccount.
// Replaces the calendar_auth_state/gmail_auth_state singletons: Status/Error
// here are the per-account auth telemetry, and GmailLastInternalDate/
// MemoryGmailLastExtractedTS are the per-account watermarks that used to live
// as workspace scalars (see migration 00043).
type GoogleAccount struct {
	ID                         int64
	Email                      string
	Label                      string
	ClientID                   string
	CalendarEnabled            bool
	GmailEnabled               bool
	Status                     string // "ok" | "error" | "revoked"
	Error                      string
	GmailLastInternalDate      float64
	MemoryGmailLastExtractedTS float64
	CreatedAt                  string
	UpdatedAt                  string
	// CompanySlug ties the account to a company bundle's OAuth client; '' =
	// our shared client or an own per-account saved client (migration
	// 00210).
	CompanySlug string
}

// CreateGoogleAccount inserts a new connected Google account and returns its ID.
func (db *DB) CreateGoogleAccount(a GoogleAccount) (int64, error) {
	res, err := db.Exec(`INSERT INTO google_accounts
        (email, label, client_id, calendar_enabled, gmail_enabled, company_slug)
        VALUES (?,?,?,?,?,?)`,
		a.Email, a.Label, a.ClientID, a.CalendarEnabled, a.GmailEnabled, a.CompanySlug)
	if err != nil {
		return 0, fmt.Errorf("creating google account: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("reading new google account id: %w", err)
	}
	return id, nil
}

// ListGoogleAccounts returns every connected Google account, oldest first.
func (db *DB) ListGoogleAccounts() ([]GoogleAccount, error) {
	rows, err := db.Query(`SELECT id, email, label, client_id, calendar_enabled, gmail_enabled,
        status, error, gmail_last_internal_date, memory_gmail_last_extracted_ts, created_at, updated_at, company_slug
        FROM google_accounts ORDER BY id ASC`)
	if err != nil {
		return nil, fmt.Errorf("listing google accounts: %w", err)
	}
	defer rows.Close()
	var out []GoogleAccount
	for rows.Next() {
		var a GoogleAccount
		if err := rows.Scan(&a.ID, &a.Email, &a.Label, &a.ClientID, &a.CalendarEnabled, &a.GmailEnabled,
			&a.Status, &a.Error, &a.GmailLastInternalDate, &a.MemoryGmailLastExtractedTS,
			&a.CreatedAt, &a.UpdatedAt, &a.CompanySlug); err != nil {
			return nil, fmt.Errorf("scanning google account: %w", err)
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// GetGoogleAccount returns a single connected Google account by ID.
func (db *DB) GetGoogleAccount(id int64) (GoogleAccount, error) {
	var a GoogleAccount
	err := db.QueryRow(`SELECT id, email, label, client_id, calendar_enabled, gmail_enabled,
        status, error, gmail_last_internal_date, memory_gmail_last_extracted_ts, created_at, updated_at, company_slug
        FROM google_accounts WHERE id = ?`, id).
		Scan(&a.ID, &a.Email, &a.Label, &a.ClientID, &a.CalendarEnabled, &a.GmailEnabled,
			&a.Status, &a.Error, &a.GmailLastInternalDate, &a.MemoryGmailLastExtractedTS,
			&a.CreatedAt, &a.UpdatedAt, &a.CompanySlug)
	if err != nil {
		return GoogleAccount{}, fmt.Errorf("getting google account %d: %w", id, err)
	}
	return a, nil
}

// UpdateGoogleAccountConnection updates the resolved email and enabled
// services for accountID — called once the OAuth grant resolves which
// services were actually approved and the account's email address — and
// gives a still-unlabeled account its automatic label (MailAccountLabel).
func (db *DB) UpdateGoogleAccountConnection(id int64, email string, calendarEnabled, gmailEnabled bool) error {
	res, err := db.Exec(`UPDATE google_accounts SET email = ?, calendar_enabled = ?, gmail_enabled = ?,
        updated_at = strftime('%Y-%m-%dT%H:%M:%SZ', 'now') WHERE id = ?`,
		email, calendarEnabled, gmailEnabled, id)
	if err != nil {
		return fmt.Errorf("updating google account %d connection: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("updating google account connection: no google_accounts row %d", id)
	}
	db.fillAccountLabelBestEffort("google_accounts", id, MailAccountLabel(email, ""))
	return nil
}

// SetGoogleAccountClient records, in one statement, the OAuth client id an
// account's grant was issued to and the company it belongs to (empty: none):
// a sign-in through a company's app (`google add --company`, which also
// re-ties a row of the same Google user, and the re-login of a tied account).
func (db *DB) SetGoogleAccountClient(id int64, clientID, companySlug string) error {
	res, err := db.Exec(`UPDATE google_accounts SET client_id = ?, company_slug = ?, updated_at = `+nowSQL+`
		WHERE id = ?`, clientID, companySlug, id)
	if err != nil {
		return fmt.Errorf("setting google account %d client: %w", id, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting google account client: no google_accounts row %d", id)
	}
	return nil
}

// DeleteGoogleAccount removes a connected Google account along with its
// calendar_calendars rows and their calendar_events, so a removed account
// leaves no ghost events behind (mirroring DeleteCalendarAccount). Its
// gmail_messages rows cascade via ON DELETE CASCADE. Deleting the events
// cascades meeting_prep_cache. An event still referenced by a
// meeting_transcripts or meeting_recaps row is spared, and so is the calendar
// row holding it, detached from the account (see
// purgeGoogleAccountCalendarsTx) — deleting it would SET NULL the recording's
// event link for good (owner decision 14). What the fresh start remembered
// of the account's mail and events (inbox_fresh_seen) goes in the same
// transaction, except that of the spared events, which moves to account 0
// (keepEventSeenTx), and so do its mail threads and the senders only its mailbox
// knows in the owner's Inbox rules (PurgeInboxRulesTx; which senders another
// mailbox knows is read before the transaction begins). Deleting a missing
// account deletes no row, mirroring DeleteEmailAccount/DeleteCalendarAccount.
func (db *DB) DeleteGoogleAccount(id int64) error {
	return db.deleteGoogleAccount(id, true)
}

// UndoNewGoogleAccount removes an account whose sign-in failed right after its
// row was made. It is DeleteGoogleAccount without the edit of the owner's Inbox
// rules: the account never held anything, and nobody asked for a wipe.
func (db *DB) UndoNewGoogleAccount(id int64) error {
	return db.deleteGoogleAccount(id, false)
}

func (db *DB) deleteGoogleAccount(id int64, cleanRules bool) error {
	ctx := context.Background()
	var known InboxRuleAddresses
	if cleanRules {
		var err error
		if known, err = db.InboxRuleAddressesElsewhere(ctx, "google", id); err != nil {
			return fmt.Errorf("deleting google account %d: %w", id, err)
		}
	}
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("deleting google account %d: %w", id, err)
	}
	defer tx.Rollback()
	if cleanRules {
		if _, err := PurgeInboxRulesTx(ctx, tx, "google", id, known); err != nil {
			return fmt.Errorf("deleting google account %d: %w", id, err)
		}
	}
	if _, err := purgeGoogleAccountCalendarsTx(tx, id); err != nil {
		return fmt.Errorf("deleting google account %d: %w", id, err)
	}
	if err := keepEventSeenTx(tx, id); err != nil {
		return err
	}
	if err := deleteFreshSeenTx(tx, "google", id); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM google_accounts WHERE id = ?`, id); err != nil {
		return fmt.Errorf("deleting google account %d: %w", id, err)
	}
	return tx.Commit()
}

// DeleteUnconfirmedGoogleAccount deletes account id only while no ok was
// ever written on it (access_ok_at empty), in one statement, and reports
// whether it did: the rollback of a row a login just created (#2559). A
// login whose ok lands first keeps the row; one whose ok comes after finds
// the row gone. Its gmail_messages cascade; a row no ok confirmed has no
// calendars to detach.
func (db *DB) DeleteUnconfirmedGoogleAccount(id int64) (bool, error) {
	res, err := db.Exec(`DELETE FROM google_accounts WHERE id = ? AND access_ok_at = ''`, id)
	if err != nil {
		return false, fmt.Errorf("deleting unconfirmed google account %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("deleting unconfirmed google account %d: %w", id, err)
	}
	return n > 0, nil
}

// SetGoogleAccountAuthState updates status/error telemetry for accountID.
// status is one of "ok", "revoked", "error".
// It also keeps the access facts (revoked_at, access_ok_at) and never writes
// over a purged row except with "ok" (account_access.go); the Gmail and
// Calendar switches stay as the login path sets them.
func (db *DB) SetGoogleAccountAuthState(accountID int64, status, errMsg string) error {
	return db.setAccountAuthState("google_accounts", authStateExtraSet["google"], accountID, status, errMsg)
}

// ClearGoogleAccountError clears a plain recorded error (status error, no
// revocation behind it) back to ok without touching the access facts: for a
// local change that made no authenticated call (a service disconnect), so it
// proves no access and must not move access_ok_at or revoked_at (#601). A
// revoked or purged row is left alone.
func (db *DB) ClearGoogleAccountError(accountID int64) error {
	if _, err := db.Exec(`UPDATE google_accounts SET status = 'ok', error = '', updated_at = `+nowSQL+`
		WHERE id = ? AND status = 'error' AND revoked_at = ''`, accountID); err != nil {
		return fmt.Errorf("clearing google account %d error: %w", accountID, err)
	}
	return nil
}

// GetGmailAccountWatermark returns the Gmail sync watermark (unix seconds, 0
// if unset or the account is missing) for accountID — the per-account
// replacement for the old workspace.gmail_last_internal_date scalar.
func (db *DB) GetGmailAccountWatermark(accountID int64) (float64, error) {
	var ts float64
	err := db.QueryRow(`SELECT gmail_last_internal_date FROM google_accounts WHERE id = ?`, accountID).Scan(&ts)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, nil
		}
		return 0, fmt.Errorf("getting gmail watermark for account %d: %w", accountID, err)
	}
	return ts, nil
}

// SetGmailAccountWatermark advances the Gmail sync watermark for accountID.
func (db *DB) SetGmailAccountWatermark(accountID int64, ts float64) error {
	res, err := db.Exec(`UPDATE google_accounts SET gmail_last_internal_date = ? WHERE id = ?`, ts, accountID)
	if err != nil {
		return fmt.Errorf("setting gmail watermark for account %d: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting gmail watermark: no google_accounts row %d", accountID)
	}
	return nil
}

// GmailDeletionsCheckedAt returns when the daily source-deletions diff last
// finished for accountID; zero when never or unparseable.
func (db *DB) GmailDeletionsCheckedAt(accountID int64) (time.Time, error) {
	var s string
	err := db.QueryRow(`SELECT deletions_checked_at FROM google_accounts WHERE id = ?`, accountID).Scan(&s)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		return time.Time{}, fmt.Errorf("getting gmail deletions stamp for account %d: %w", accountID, err)
	}
	t, perr := time.Parse(time.RFC3339, s)
	if perr != nil {
		return time.Time{}, nil //nolint:nilerr // an empty or unparseable stamp means "never checked".
	}
	return t, nil
}

// SetGmailDeletionsCheckedAt stamps the daily source-deletions diff.
func (db *DB) SetGmailDeletionsCheckedAt(accountID int64, t time.Time) error {
	res, err := db.Exec(`UPDATE google_accounts SET deletions_checked_at = ? WHERE id = ?`,
		t.UTC().Format(time.RFC3339), accountID)
	if err != nil {
		return fmt.Errorf("setting gmail deletions stamp for account %d: %w", accountID, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("setting gmail deletions stamp: no google_accounts row %d", accountID)
	}
	return nil
}
