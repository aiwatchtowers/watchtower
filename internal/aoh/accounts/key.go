// Package accounts maps the workspace account key (spec §5.1) to this
// host's account rows: the key both hosts give one provider account
// (AccountKey), the verified map from key to local id that Apply reads
// (handback_account_map: Verify writes it, Mapper reads it, the account
// purge steps delete it), the projected sync watermarks of an account row
// (ProjectCursors), and the accounts a peer's batch waits on
// (StalledAccounts).
package accounts

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"watchtower/internal/db"
)

// ErrNoAccount means there is no account row of that source and id here.
var ErrNoAccount = errors.New("aoh accounts: no such account")

// ErrNoIdentity means the account row does not hold its provider identity
// (an ICS calendar: its feed URL lives in the keychain, not the row), so
// its key exists only once Verify has mapped it.
var ErrNoIdentity = errors.New("aoh accounts: the account row holds no provider identity")

// AccountKey is the workspace account key of this host's account of source
// (slack, google, imap, jira, linear, calendar) with id localID: the source
// and the provider's stable identity, the same on every host that signed
// the account in.
//
//	slack     slack:<team_id>:<user id, unnamespaced>
//	google    google:<lowercase address>
//	imap      imap:<provider>:<lowercase host>:<port>:<lowercase address>:<folder>
//	jira      jira:<cloud_id>:<owner_account_id>
//	linear    linear:<org_id>:<owner_user_id>
//	calendar  calendar:caldav:<escaped username>@<url> (caldavIdentity); an ICS feed has none in the row (ErrNoIdentity)
//
// An account whose row lacks the identity (a sign-in that has not answered
// it yet) has no key: ErrNoIdentity, and its rows wait unpacked.
func AccountKey(db *sql.DB, source string, localID int64) (string, error) {
	return accountKey(context.Background(), db, source, localID)
}

type querier interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func accountKey(ctx context.Context, q querier, source string, id int64) (string, error) {
	var parts []string
	var err error
	switch source {
	case "slack":
		// A per-account read through slackAccountColumns (OWNER-01's
		// allowed shape): this account's own signed-in user is part of its
		// key, never the workspace owner.
		var a db.SlackAccount
		a, err = db.SlackAccountVia(ctx, q, id)
		user := a.CurrentUserID
		if _, raw, ok := strings.Cut(user, ":"); ok {
			user = raw // namespaced by the local account id, which differs per host
		}
		parts = []string{a.TeamID, user}
	case "google":
		var email string
		err = q.QueryRowContext(ctx, `SELECT email FROM google_accounts WHERE id = ?`, id).Scan(&email)
		parts = []string{strings.ToLower(email)}
	case "imap":
		var provider, host, email, folder string
		var port int64
		err = q.QueryRowContext(ctx, `SELECT provider, host, port, email_address, folder FROM email_accounts WHERE id = ?`, id).Scan(&provider, &host, &port, &email, &folder)
		parts = []string{provider, strings.ToLower(host), fmt.Sprint(port), strings.ToLower(email), folder}
		if provider == "outlook" {
			parts[1], parts[2] = "", "" // Outlook: the address is the identity
		}
	case "jira":
		var cloud, owner string
		err = q.QueryRowContext(ctx, `SELECT cloud_id, owner_account_id FROM jira_accounts WHERE id = ?`, id).Scan(&cloud, &owner)
		parts = []string{cloud, owner}
	case "linear":
		var org, owner string
		err = q.QueryRowContext(ctx, `SELECT org_id, owner_user_id FROM linear_accounts WHERE id = ?`, id).Scan(&org, &owner)
		parts = []string{org, owner}
	case "calendar":
		var provider, user, u string
		err = q.QueryRowContext(ctx, `SELECT provider, username, url FROM calendar_accounts WHERE id = ?`, id).Scan(&provider, &user, &u)
		if err == nil && provider != "caldav" {
			return "", fmt.Errorf("%w: %s calendar %d", ErrNoIdentity, provider, id)
		}
		parts = []string{"caldav", caldavIdentity(user, u)}
	default:
		return "", fmt.Errorf("aoh accounts: unknown account source %q", source)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("%w: %s %d", ErrNoAccount, source, id)
	}
	if err != nil {
		return "", fmt.Errorf("aoh accounts: reading %s account %d: %w", source, id, err)
	}
	for i, p := range parts {
		// An Outlook mailbox has no host or port: only its address counts.
		if p == "" && (source != "imap" || i == 3) {
			return "", fmt.Errorf("%w: %s %d", ErrNoIdentity, source, id)
		}
	}
	return source + ":" + strings.Join(parts, ":"), nil
}

// caldavIdentity is a CalDAV account's identity in its key: the username
// query-escaped (an address keeps no "@", so the first "@" ends it) and
// the server URL without userinfo, query or fragment (any of them can carry
// a secret), host lowercased, no trailing "/". "" (no key, ErrNoIdentity)
// without a username or a URL with a host.
func caldavIdentity(user, raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if strings.TrimSpace(user) == "" || err != nil || u.Host == "" {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	u.Host = strings.ToLower(u.Host)
	return url.QueryEscape(user) + "@" + strings.TrimRight(u.String(), "/")
}

// icsKey is an ICS feed's key: its feed URL (the provider identity Verify
// is given) hashed, so the key never carries the feed's secret path.
func icsKey(feedURL string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(feedURL)))
	return "calendar:ics:" + hex.EncodeToString(sum[:16])
}

// display is a key in the form shown to the owner: the source and the
// identity a person recognises, no secret (an ICS key is a hash already).
func display(key string) string {
	src, rest, _ := strings.Cut(key, ":")
	switch src {
	case "imap":
		p := strings.Split(rest, ":")
		if len(p) >= 4 {
			return "mail " + p[3]
		}
	case "calendar":
		kind, id, _ := strings.Cut(rest, ":")
		if kind == "caldav" {
			esc, u, _ := strings.Cut(id, "@") // the username is escaped: no "@" in it
			user, err := url.QueryUnescape(esc)
			if err != nil {
				user = esc
			}
			if pu, err := url.Parse(u); err == nil && pu.Host != "" {
				return "calendar " + user + " on " + pu.Host
			}
			return "calendar " + user
		}
		if len(id) > 8 {
			id = id[:8]
		}
		return "calendar feed " + id
	case "unkeyed":
		s, _, _ := strings.Cut(rest, ":")
		return s + " account with no key on the other host"
	}
	return src + " " + rest
}
