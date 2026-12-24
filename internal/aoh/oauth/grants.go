package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub/transport"
)

// Host account states for applied/<aoh> (UI spec §2.4).
const (
	StateSignedIn = "signed_in"
	StateRevoked  = "revoked"
	StateError    = "error"
)

// grantTables names each account source's table and display column. Only
// columns that carry no secret are read.
var grantTables = map[string][2]string{
	"google":   {"google_accounts", "email"},
	"slack":    {"slack_accounts", "team_name"},
	"jira":     {"jira_accounts", "site_name"},
	"linear":   {"linear_accounts", "org_name"},
	"imap":     {"email_accounts", "email_address"},
	"calendar": {"calendar_accounts", "label"},
}

// HostGrants lists the accounts and MCP connections signed in on this
// host, for the runner's applied/<aoh> record, with each account's
// access_ok_at where its table has one (purgeable sources: P12's access
// stamp). An account is one with a
// handback_account_map row (accounts.Verify ran: every AOH sign-in and
// every account the Mac's baseline brought). Revoked: the row's status
// says so, or a revoked purge is scheduled or running for it. The error
// column is never read: a provider's message is no peer payload.
func HostGrants(ctx context.Context, d *sql.DB) ([]journal.HostAccount, []journal.HostConnection, error) {
	type mapped struct {
		key, source string
		id          int64
	}
	var ms []mapped
	// The map is read whole and closed before the per-account reads: a
	// one-connection pool would wait on the open rows.
	if err := func() error {
		rows, err := d.QueryContext(ctx, `SELECT account_key, account_source, account_id FROM handback_account_map ORDER BY account_key`)
		if err != nil {
			return fmt.Errorf("aoh oauth: listing accounts: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var m mapped
			if err := rows.Scan(&m.key, &m.source, &m.id); err != nil {
				return err
			}
			ms = append(ms, m)
		}
		return rows.Err()
	}(); err != nil {
		return nil, nil, err
	}
	var accs []journal.HostAccount
	for _, m := range ms {
		tbl, ok := grantTables[m.source]
		if !ok {
			continue
		}
		var display, status, accessOK string
		access := `''`
		if purgeable(m.source) { // the tables with access facts (migration 00148)
			access = `access_ok_at`
		}
		err := d.QueryRowContext(ctx, `SELECT `+tbl[1]+`, status, `+access+` FROM `+tbl[0]+` WHERE id = ?`, m.id).Scan(&display, &status, &accessOK)
		if err == sql.ErrNoRows {
			continue // removed since; the map row goes with the next verify
		}
		if err != nil {
			return nil, nil, fmt.Errorf("aoh oauth: reading %s account: %w", m.source, err)
		}
		state := StateSignedIn
		switch status {
		case "ok":
		case "revoked":
			state = StateRevoked
		case "removed", "purged":
			continue
		default:
			state = StateError
		}
		if state != StateRevoked && purgeable(m.source) {
			var n int
			if err := d.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_purges WHERE source = ? AND account_id = ?
				AND reason = 'revoked' AND state IN ('scheduled','running')`, m.source, m.id).Scan(&n); err != nil {
				return nil, nil, fmt.Errorf("aoh oauth: reading purges: %w", err)
			}
			if n > 0 {
				state = StateRevoked
			}
		}
		accs = append(accs, journal.HostAccount{Key: m.key, Source: m.source, Display: display, State: state, AccessOK: accessOK})
	}

	crows, err := d.QueryContext(ctx, `SELECT name, url, status FROM external_connections WHERE kind = 'http' ORDER BY name`)
	if err != nil {
		return nil, nil, fmt.Errorf("aoh oauth: listing connections: %w", err)
	}
	defer crows.Close()
	var conns []journal.HostConnection
	for crows.Next() {
		var c journal.HostConnection
		var status string
		if err := crows.Scan(&c.Name, &c.URL, &status); err != nil {
			return nil, nil, err
		}
		c.URL = bareURL(c.URL)
		switch status {
		case "ok":
			c.State = StateSignedIn
		case "revoked":
			c.State = StateRevoked
		default:
			c.State = StateError
		}
		conns = append(conns, c)
	}
	return accs, conns, crows.Err()
}

// bareURL drops a URL's user info, query and fragment: a server's URL
// may carry an API key there.
func bareURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment = nil, "", "", ""
	u.ForceQuery = false
	return u.String()
}

func purgeable(source string) bool {
	switch source {
	case "slack", "google", "jira", "linear":
		return true
	}
	return false
}

// Erase removes every flow file of this host (unlink, spec §6.5): an
// unlinked host keeps no verifier.
func Erase(hubDir string) error {
	if err := os.RemoveAll(filepath.Join(hubDir, pendingDir)); err != nil {
		return fmt.Errorf("aoh oauth: erasing flows: %w", err)
	}
	return nil
}

// HostList is the AOH's sign-ins as the Mac reads them from applied/<aoh>
// (UI spec §2.4): AsOf is the record's relay time, RelayNow the relay's
// clock at the read, so a caller judges staleness in one clock.
type HostList struct {
	Found       bool                     `json:"found"`
	Accounts    []journal.HostAccount    `json:"accounts"`
	Connections []journal.HostConnection `json:"connections"`
	AsOf        time.Time                `json:"as_of"`
	RelayNow    time.Time                `json:"relay_now"`
}

// ReadHostList reads applied/<aohHost> from the peer zone. A record that
// does not open (another link's key) or decode counts as not found: the
// screen then shows the host's list as unknown, never a guess.
func ReadHostList(ctx context.Context, t transport.Transport, zone string, keys peer.KeyRing, aohHost string) (HostList, error) {
	name := peer.AppliedPrefix + aohHost
	var (
		since uint64
		rec   *transport.Stored
		out   HostList
	)
	for {
		b, err := t.Changes(ctx, zone, since)
		if err != nil {
			return HostList{}, fmt.Errorf("aoh oauth: reading the peer zone: %w", err)
		}
		for i := range b.Changed {
			if b.Changed[i].Name == name {
				rec = &b.Changed[i]
			}
		}
		if slices.Contains(b.Deleted, name) {
			rec = nil
		}
		since, out.RelayNow = b.NewSeq, b.RelayNow
		if !b.More {
			break
		}
	}
	if rec == nil {
		return out, nil
	}
	plain, err := peer.Open(keys, name, rec.Envelope)
	if err != nil {
		return out, nil //nolint:nilerr // a record this key ring cannot open reads as no list (Found false)
	}
	var a journal.AppliedRecord
	if err := json.Unmarshal(plain, &a); err != nil || a.Host != aohHost {
		return out, nil //nolint:nilerr // a malformed or foreign record reads as no list
	}
	if !a.Grants {
		// Written by a writer that does not publish the lists (a resend
		// request): no list, not an empty one.
		return out, nil
	}
	out.Found, out.Accounts, out.Connections, out.AsOf = true, a.Accounts, a.Connections, rec.SavedAt
	return out, nil
}

// RemoteConnectionIDs lists the ids of the MCP connections HostGrants
// reports (the remote ones, with a sign-in of this host), by the same
// rule, for the unlink's wipe; a local (stdio) one is never in it, even
// with a URL stored on it.
func RemoteConnectionIDs(ctx context.Context, d *sql.DB) ([]int64, error) {
	rows, err := d.QueryContext(ctx, `SELECT id FROM external_connections WHERE kind = 'http' ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("aoh oauth: listing connections: %w", err)
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
