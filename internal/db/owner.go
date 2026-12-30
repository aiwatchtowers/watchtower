package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// ErrNoOwner is returned by owner-scoped writers when no connected account
// yields an owner identity (ResolveOwner returned an unknown Owner).
var ErrNoOwner = errors.New("no owner identity: connect Slack, Google, Jira, Linear or an email account first")

// OwnerSource names the ResolveOwner rung that produced Owner.ID.
type OwnerSource string

const (
	OwnerSourceNone   OwnerSource = ""
	OwnerSourceSlack  OwnerSource = "slack"
	OwnerSourceGoogle OwnerSource = "google"
	OwnerSourceJira   OwnerSource = "jira"
	OwnerSourceLinear OwnerSource = "linear"
	OwnerSourceEmail  OwnerSource = "email"
)

// Owner is the one person this install belongs to. ID is the stable key
// owner-scoped rows (user_profile, day plans, …) are stored under; its shape
// depends on the rung that produced it: the namespaced Slack user id
// ("1:U123"), "google:<lower-cased email>", "jira:<atlassian account id>",
// "linear:<linear user id>", or "email:<lower-cased mailbox address>".
// The other fields are enriched from every connected source.
type Owner struct {
	ID            string
	Source        OwnerSource
	SlackUserID   string
	Email         string
	JiraAccountID string
	DisplayName   string
	// LinearUserIDs is the owner's Linear user id on every enabled,
	// non-removed account (one per workspace), by account id; nil when none.
	LinearUserIDs []string
}

// Known reports whether any rung produced an owner identity.
func (o Owner) Known() bool { return o.ID != "" }

// ownerJira is the Jira rung's row: the connecting person's own Atlassian
// identity on the first enabled, non-removed account that recorded one.
type ownerJira struct {
	AccountID   string
	Email       string
	DisplayName string
}

// ownerLinear is the Linear rung's row: the connecting person's own Linear
// identity on the first enabled, non-removed account that recorded one.
type ownerLinear struct {
	UserID      string
	Email       string
	DisplayName string
}

// ownerRungs is every rung's row, read once per ResolveOwner.
type ownerRungs struct {
	slackID     string
	googleEmail string
	jira        ownerJira
	linear      ownerLinear
	mailbox     string
}

// ResolveOwner returns the one owner identity of this install: Slack account
// #1 → Google account #1 → Jira account #1 → Linear account #1 → email
// (IMAP/Outlook) account #1 (spec 2026-09-25). The Swift twin is
// WatchtowerCore/Database/Queries/OwnerQueries.swift — change both together.
// Every field is enriched from every source, independent of which rung
// produced ID. No connected identity → the zero Owner and a nil error.
func (db *DB) ResolveOwner() (Owner, error) { return resolveOwner(db) }

// ResolveOwnerTx is ResolveOwner inside the caller's transaction: the pool
// has one connection, so a reader that holds a transaction cannot ask db.
func ResolveOwnerTx(tx *sql.Tx) (Owner, error) { return resolveOwner(tx) }

// ownerQuerier is what the owner is read from: a *DB or a *sql.Tx.
type ownerQuerier interface {
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

func resolveOwner(q ownerQuerier) (Owner, error) {
	r, err := readOwnerRungs(q)
	if err != nil {
		return Owner{}, err
	}
	o := Owner{SlackUserID: r.slackID}
	o.ID, o.Source = r.winner()
	if o.ID == "" {
		return Owner{}, nil
	}
	return enrichOwner(q, o, r)
}

// readOwnerRungs reads each rung's row.
func readOwnerRungs(q ownerQuerier) (ownerRungs, error) {
	var r ownerRungs
	var err error
	if r.slackID, err = ownerSlackID(q); err != nil {
		return r, err
	}
	if r.googleEmail, err = ownerGoogleEmail(q); err != nil {
		return r, err
	}
	if r.jira, err = ownerJiraAccount(q); err != nil {
		return r, err
	}
	if r.linear, err = ownerLinearAccount(q); err != nil {
		return r, err
	}
	r.mailbox, err = ownerMailbox(q)
	return r, err
}

// winner is the first rung that matched: its owner id and source, or "" and
// OwnerSourceNone when none did.
func (r ownerRungs) winner() (string, OwnerSource) {
	switch {
	case r.slackID != "":
		return r.slackID, OwnerSourceSlack
	case r.googleEmail != "":
		return "google:" + strings.ToLower(r.googleEmail), OwnerSourceGoogle
	case r.jira.AccountID != "":
		return "jira:" + r.jira.AccountID, OwnerSourceJira
	case r.linear.UserID != "":
		return "linear:" + r.linear.UserID, OwnerSourceLinear
	case r.mailbox != "":
		return "email:" + strings.ToLower(r.mailbox), OwnerSourceEmail
	default:
		return "", OwnerSourceNone
	}
}

// RequireOwner is ResolveOwner for callers that cannot act without an owner
// (OWNER-02): an unknown owner is ErrNoOwner, never a silent empty key.
func (db *DB) RequireOwner() (Owner, error) {
	o, err := db.ResolveOwner()
	if err != nil {
		return Owner{}, err
	}
	if !o.Known() {
		return Owner{}, ErrNoOwner
	}
	return o, nil
}

// OwnerAccount is one Slack, Jira or Linear account and who the owner is on
// it: UserID is "" while the account has not recorded that.
type OwnerAccount struct {
	Source  OwnerSource
	ID      int64
	Enabled bool
	UserID  string
}

// OwnerAccountsTx lists the owner's own id on every Slack, Jira and Linear
// account that is neither removed nor purged, a switched-off one included:
// what it synced is still here. ResolveOwner names one identity; this is for
// a reader that must recognise the owner on each account.
func OwnerAccountsTx(ctx context.Context, tx *sql.Tx) ([]OwnerAccount, error) {
	rows, err := tx.QueryContext(ctx, `SELECT ?, id, enabled, current_user_id FROM slack_accounts WHERE status NOT IN ('removed', 'purged')
		UNION ALL SELECT ?, id, enabled, owner_account_id FROM jira_accounts WHERE status NOT IN ('removed', 'purged')
		UNION ALL SELECT ?, id, enabled, owner_user_id FROM linear_accounts WHERE status NOT IN ('removed', 'purged')
		ORDER BY 1, 2`, OwnerSourceSlack, OwnerSourceJira, OwnerSourceLinear)
	if err != nil {
		return nil, fmt.Errorf("listing the owner's accounts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var out []OwnerAccount
	for rows.Next() {
		var a OwnerAccount
		if err := rows.Scan(&a.Source, &a.ID, &a.Enabled, &a.UserID); err != nil {
			return nil, fmt.Errorf("scanning an owner's account: %w", err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing the owner's accounts: %w", err)
	}
	return out, nil
}

// ownerSlackID is the Slack rung: account #1's namespaced current_user_id,
// unless that account was removed or purged (a purged account counts as
// removed everywhere, ask #491). "" when there is no such account.
func ownerSlackID(q ownerQuerier) (string, error) {
	var id string
	err := q.QueryRow(`SELECT current_user_id FROM slack_accounts WHERE id = 1 AND status NOT IN ('removed', 'purged')`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolving owner slack id: %w", err)
	}
	return id, nil
}

// ownerGoogleEmail is the Google rung: the first connected Google account's
// email, as stored (the caller lower-cases it for the ID only).
func ownerGoogleEmail(q ownerQuerier) (string, error) {
	var email string
	err := q.QueryRow(`SELECT email FROM google_accounts WHERE email != '' AND status != 'purged' ORDER BY id LIMIT 1`).Scan(&email)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolving owner google email: %w", err)
	}
	return email, nil
}

// ownerJiraAccount is the Jira rung: the first enabled, non-removed Jira
// account that recorded its connecting person's identity (migration 00071).
func ownerJiraAccount(q ownerQuerier) (ownerJira, error) {
	var j ownerJira
	err := q.QueryRow(`SELECT owner_account_id, owner_email, owner_display_name FROM jira_accounts
		WHERE enabled = 1 AND status NOT IN ('removed', 'purged') AND owner_account_id != '' ORDER BY id LIMIT 1`).
		Scan(&j.AccountID, &j.Email, &j.DisplayName)
	if errors.Is(err, sql.ErrNoRows) {
		return ownerJira{}, nil
	}
	if err != nil {
		return ownerJira{}, fmt.Errorf("resolving owner jira account: %w", err)
	}
	return j, nil
}

// ownerLinearAccount is the Linear rung: the first enabled, non-removed Linear
// account that recorded its connecting person's identity (viewer at connect).
func ownerLinearAccount(q ownerQuerier) (ownerLinear, error) {
	var l ownerLinear
	err := q.QueryRow(`SELECT owner_user_id, owner_email, owner_display_name FROM linear_accounts
		WHERE enabled = 1 AND status NOT IN ('removed', 'purged') AND owner_user_id != '' ORDER BY id LIMIT 1`).
		Scan(&l.UserID, &l.Email, &l.DisplayName)
	if errors.Is(err, sql.ErrNoRows) {
		return ownerLinear{}, nil
	}
	if err != nil {
		return ownerLinear{}, fmt.Errorf("resolving owner linear account: %w", err)
	}
	return l, nil
}

// ownerMailbox is the email rung: the address of the first connected
// IMAP/Outlook mailbox whose address looks like one (an '@' after at least one
// character — a bare login such as "jdoe" or "DOMAIN\jdoe" identifies no one),
// as stored (the caller lower-cases it for the ID only). It comes after every
// other rung so no existing install's owner id changes.
func ownerMailbox(q ownerQuerier) (string, error) {
	var addr string
	err := q.QueryRow(`SELECT email_address FROM email_accounts WHERE instr(email_address, '@') > 1 ORDER BY id LIMIT 1`).Scan(&addr)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolving owner mailbox: %w", err)
	}
	return addr, nil
}

// ownerLinearUserIDs lists the owner's Linear user id on every enabled,
// non-removed account (one per workspace), by account id. nil when none.
func ownerLinearUserIDs(q ownerQuerier) ([]string, error) {
	rows, err := q.Query(`SELECT owner_user_id FROM linear_accounts
		WHERE enabled = 1 AND status NOT IN ('removed', 'purged') AND owner_user_id != '' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("listing owner linear user ids: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scanning owner linear user id: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("listing owner linear user ids: %w", err)
	}
	return ids, nil
}

// enrichOwner fills Email, JiraAccountID, DisplayName and LinearUserIDs from
// every source, whichever rung produced o.ID.
func enrichOwner(q ownerQuerier, o Owner, r ownerRungs) (Owner, error) {
	var slackUser *User
	if o.SlackUserID != "" {
		u, err := getUserByID(q, o.SlackUserID)
		if err != nil {
			return Owner{}, fmt.Errorf("resolving owner slack user: %w", err)
		}
		slackUser = u
	}
	o.Email = ownerEmail(slackUser, r)
	jiraID, err := ownerJiraID(q, o.SlackUserID, r.jira)
	if err != nil {
		return Owner{}, err
	}
	o.JiraAccountID = jiraID
	o.DisplayName = ownerDisplayName(slackUser, r.jira, r.linear, o.Email)
	linearIDs, err := ownerLinearUserIDs(q)
	if err != nil {
		return Owner{}, err
	}
	o.LinearUserIDs = linearIDs
	return o, nil
}

// ownerEmail: the Slack user's email, else the Google email, else the Jira
// owner email, else the Linear owner email, else the mailbox address.
func ownerEmail(slackUser *User, r ownerRungs) string {
	if slackUser != nil && slackUser.Email != "" {
		return slackUser.Email
	}
	for _, e := range []string{r.googleEmail, r.jira.Email, r.linear.Email} {
		if e != "" {
			return e
		}
	}
	return r.mailbox
}

// ownerDisplayName: the Slack user's display name (else real name), else the
// Jira owner display name, else the Linear one, else the email's local part with its case kept.
func ownerDisplayName(slackUser *User, jira ownerJira, linear ownerLinear, email string) string {
	if slackUser != nil {
		if slackUser.DisplayName != "" {
			return slackUser.DisplayName
		}
		if slackUser.RealName != "" {
			return slackUser.RealName
		}
	}
	if jira.DisplayName != "" {
		return jira.DisplayName
	}
	if linear.DisplayName != "" {
		return linear.DisplayName
	}
	local, _, _ := strings.Cut(email, "@")
	return local
}

// ownerJiraID: the authoritative Jira owner id (GET /myself, 00071), else the
// fuzzy jira_user_map bridge from the Slack user id.
func ownerJiraID(q ownerQuerier, slackUserID string, jira ownerJira) (string, error) {
	if jira.AccountID != "" {
		return jira.AccountID, nil
	}
	return ownerJiraFromUserMap(q, slackUserID)
}

// ownerJiraFromUserMap returns the first Atlassian account id jira_user_map
// maps to slackUserID, matching both the namespaced and the bare form (the
// map was namespaced by migration 00048, but older rows may carry the bare
// id — the inbox atlassianIDsForUser rule). "" when unmapped.
func ownerJiraFromUserMap(q ownerQuerier, slackUserID string) (string, error) {
	if slackUserID == "" {
		return "", nil
	}
	alt := "1:" + slackUserID
	if trimmed, ok := strings.CutPrefix(slackUserID, "1:"); ok {
		alt = trimmed
	}
	var id string
	err := q.QueryRow(`SELECT jira_account_id FROM jira_user_map WHERE slack_user_id IN (?, ?)
		ORDER BY slack_user_id = ? DESC, jira_account_id LIMIT 1`, slackUserID, alt, slackUserID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolving owner jira id from user map: %w", err)
	}
	return id, nil
}

// OwnerKnownTx reports, inside the caller's transaction, whether
// ResolveOwner finds an owner: any of its rungs is set (OWNER-01; the
// Desktop's OwnerQueries.resolve(db).isKnown).
func OwnerKnownTx(ctx context.Context, tx *sql.Tx) (bool, error) {
	var known bool
	err := tx.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM slack_accounts WHERE id = 1 AND status NOT IN ('removed', 'purged') AND current_user_id != '')
		OR EXISTS (SELECT 1 FROM google_accounts WHERE email != '' AND status != 'purged')
		OR EXISTS (SELECT 1 FROM jira_accounts
			WHERE enabled = 1 AND status NOT IN ('removed', 'purged') AND owner_account_id != '')
		OR EXISTS (SELECT 1 FROM linear_accounts
			WHERE enabled = 1 AND status NOT IN ('removed', 'purged') AND owner_user_id != '')
		OR EXISTS (SELECT 1 FROM email_accounts WHERE instr(email_address, '@') > 1)`).Scan(&known)
	if err != nil {
		return false, fmt.Errorf("resolving the owner: %w", err)
	}
	return known, nil
}
