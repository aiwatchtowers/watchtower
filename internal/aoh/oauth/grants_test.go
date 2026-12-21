package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
)

func grantsDB(t *testing.T) *sql.DB {
	t.Helper()
	d := db.OpenTestDB(t).DB
	d.SetMaxOpenConns(1)
	_, err := d.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = journal.InstallTriggers(context.Background(), d, journal.RoleAOH)
	require.NoError(t, err)
	return d
}

func mustExec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err)
}

// TestAOHAccountsListHasNoSecrets: the host's accounts and connections
// carry names and states only — never an error text (a provider's
// message), a token or a URL's key.
func TestAOHAccountsListHasNoSecrets(t *testing.T) {
	d := grantsDB(t)
	mustExec(t, d, `INSERT INTO google_accounts (id, email, label, client_id, status, error) VALUES (1, 'owner@example.com', '', 'cid', 'error', 'invalid_grant token=secret-canary')`)
	mustExec(t, d, `INSERT INTO handback_account_map (account_key, account_source, account_id, verified_at) VALUES ('google:owner@example.com', 'google', 1, '2026-12-14T10:00:00Z')`)
	mustExec(t, d, `INSERT INTO external_connections (name, kind, url, status, error) VALUES ('docs', 'http', 'https://user:pw-canary@mcp.example.com/sse?key=key-canary#frag', 'ok', '')`)
	mustExec(t, d, `INSERT INTO external_connections (name, kind, command, status) VALUES ('local', 'stdio', 'run --token cmd-canary', 'ok')`)

	accs, conns, err := HostGrants(t.Context(), d)
	require.NoError(t, err)
	require.Equal(t, []journal.HostAccount{{Key: "google:owner@example.com", Source: "google", Display: "owner@example.com", State: StateError}}, accs)
	require.Equal(t, []journal.HostConnection{{Name: "docs", URL: "https://mcp.example.com/sse", State: StateSignedIn}}, conns)

	buf, err := json.Marshal(journal.AppliedRecord{Format: 1, Host: "aoh", Accounts: accs, Connections: conns})
	require.NoError(t, err)
	for _, c := range []string{"secret-canary", "pw-canary", "key-canary", "cmd-canary", "cid"} {
		assert.NotContains(t, string(buf), c)
	}
}

// TestAOHRevokedGrantAsksToSignInAgain: a grant the provider revoked on
// the AOH (status revoked, or a revoked purge pending) shows as revoked,
// which the Mac's screen turns into "sign in again on the always-on host".
func TestAOHRevokedGrantAsksToSignInAgain(t *testing.T) {
	d := grantsDB(t)
	mustExec(t, d, `INSERT INTO google_accounts (id, email, label, client_id) VALUES (1, 'a@example.com', '', '')`)
	mustExec(t, d, `INSERT INTO slack_accounts (id, team_name, status) VALUES (2, 'Acme', 'revoked')`)
	mustExec(t, d, `INSERT INTO handback_account_map (account_key, account_source, account_id, verified_at) VALUES
		('google:a@example.com', 'google', 1, 'x'), ('slack:T1:U1', 'slack', 2, 'x')`)
	accs, _, err := HostGrants(t.Context(), d)
	require.NoError(t, err)
	require.Len(t, accs, 2)
	assert.Equal(t, StateSignedIn, accs[0].State)
	assert.Equal(t, StateRevoked, accs[1].State)

	// The purge sweep marked the google grant revoked (row status kept).
	mustExec(t, d, `INSERT INTO account_purges (source, account_id, reason, due_at) VALUES ('google', 1, 'revoked', '2026-12-15T00:00:00Z')`)
	accs, _, err = HostGrants(t.Context(), d)
	require.NoError(t, err)
	assert.Equal(t, StateRevoked, accs[0].State)

	// A finished or cancelled purge no longer counts.
	mustExec(t, d, `UPDATE account_purges SET state = 'cancelled'`)
	accs, _, err = HostGrants(t.Context(), d)
	require.NoError(t, err)
	assert.Equal(t, StateSignedIn, accs[0].State)
}

// TestAOHRevokedGrantOnAOHKeepsMacGrant: the revoke on the AOH changes
// only the AOH's own rows: the account tables are HostLocal, so nothing
// lands in the journal for the Mac, and the AOH's token file goes while
// the Mac's grant (on another machine) is untouched by construction.
func TestAOHRevokedGrantOnAOHKeepsMacGrant(t *testing.T) {
	d := grantsDB(t)
	var before int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM handback_log`).Scan(&before))
	mustExec(t, d, `INSERT INTO google_accounts (id, email, label, client_id) VALUES (1, 'a@example.com', '', '')`)
	mustExec(t, d, `UPDATE google_accounts SET status = 'revoked' WHERE id = 1`)
	mustExec(t, d, `INSERT INTO account_purges (source, account_id, reason, due_at) VALUES ('google', 1, 'revoked', 'x')`)
	var after int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM handback_log`).Scan(&after))
	assert.Equal(t, before, after, "a revoke on the AOH ships nothing to the Mac")
	// Control: a journalled table does log here.
	mustExec(t, d, `INSERT INTO inbox_items (id, channel_id, message_ts, sender_user_id, trigger_type, status) VALUES (1, '3:C1', '1700000000.000100', '3:U1', 'mention', 'pending')`)
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM handback_log`).Scan(&after))
	assert.Greater(t, after, before, "the triggers are installed")
}

func TestEraseRemovesFlows(t *testing.T) {
	dir := t.TempDir()
	s := newPendingStore(dir)
	require.NoError(t, s.save("0123456789abcdef0123456789abcdef", pending{Verifier: "v"}))
	require.NoError(t, Erase(dir))
	_, err := os.Stat(s.dir)
	assert.True(t, os.IsNotExist(err))
	require.NoError(t, Erase(dir), "erasing twice is fine")
}

// TestAOHAccountsListCarriesAsOf: the Mac reads the host's list with the
// relay time of the record's write, so a stale list is shown as stale.
func TestAOHAccountsListCarriesAsOf(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	written := w.now
	rec := journal.AppliedRecord{Format: 1, Host: "aoh-1", Grants: true,
		Accounts: []journal.HostAccount{{Key: "google:a@example.com", Source: "google", Display: "a@example.com", State: StateSignedIn}}}
	buf, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, w.aoh.Put(ctx, peer.AppliedPrefix+"aoh-1", buf))
	w.advance(11 * time.Minute)

	got, err := ReadHostList(ctx, w.f, w.zoneName, oneRing{w.key}, "aoh-1")
	require.NoError(t, err)
	require.True(t, got.Found)
	assert.Equal(t, rec.Accounts, got.Accounts)
	assert.True(t, got.AsOf.Equal(written), "as_of is the write's relay time")
	assert.True(t, got.RelayNow.Equal(written.Add(11*time.Minute)))

	// Another host's record, or none: not found.
	got, err = ReadHostList(ctx, w.f, w.zoneName, oneRing{w.key}, "aoh-2")
	require.NoError(t, err)
	assert.False(t, got.Found)
}

// putSaver saves records through a test world's AOH zone.
type putSaver struct {
	put func(ctx context.Context, name string, plain []byte) error
}

func (s putSaver) SaveRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	return 0, s.put(ctx, name, plain)
}

func (s putSaver) ReplaceRecord(ctx context.Context, name string, plain []byte) (uint64, error) {
	return 0, s.put(ctx, name, plain)
}

// TestAOHResendRequestDoesNotEmptyHostList: applied/<aoh> has two writers
// on the AOH, the runner's grant publication and journal.RequestResend.
// A resend request written after the publication carries no lists; the
// Mac reads the host's list as unknown (Found false), never as empty
// (which would mark every account "not signed in").
func TestAOHResendRequestDoesNotEmptyHostList(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	rec := journal.AppliedRecord{Format: 1, Host: "aoh-1", Grants: true,
		Accounts: []journal.HostAccount{{Key: "google:a@example.com", Source: "google", Display: "a@example.com", State: StateSignedIn}}}
	buf, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, w.aoh.Put(ctx, peer.AppliedPrefix+"aoh-1", buf))
	got, err := ReadHostList(ctx, w.f, w.zoneName, oneRing{w.key}, "aoh-1")
	require.NoError(t, err)
	require.True(t, got.Found)

	d := grantsDB(t)
	require.NoError(t, journal.RequestResend(ctx, d, putSaver{w.aoh.Put}, "aoh-1", "mac-1", "b1", 7))
	got, err = ReadHostList(ctx, w.f, w.zoneName, oneRing{w.key}, "aoh-1")
	require.NoError(t, err)
	assert.False(t, got.Found, "a resend request is no list")
	assert.Empty(t, got.Accounts)
}

// TestAOHHostGrantsCarryAccessStamp: each account of a source with access
// facts carries its access_ok_at (P12's access stamp, decision 53); a
// source without the column (IMAP) carries none.
func TestAOHHostGrantsCarryAccessStamp(t *testing.T) {
	d := grantsDB(t)
	mustExec(t, d, `INSERT INTO google_accounts (id, email, label, client_id, access_ok_at) VALUES (1, 'a@example.com', '', '', '2026-12-10T08:00:00Z')`)
	mustExec(t, d, `INSERT INTO email_accounts (id, provider, email_address) VALUES (2, 'imap', 'b@example.com')`)
	mustExec(t, d, `INSERT INTO handback_account_map (account_key, account_source, account_id, verified_at) VALUES
		('google:a@example.com', 'google', 1, 'x'), ('imap:b@example.com', 'imap', 2, 'x')`)
	accs, _, err := HostGrants(t.Context(), d)
	require.NoError(t, err)
	require.Len(t, accs, 2)
	assert.Equal(t, "2026-12-10T08:00:00Z", accs[0].AccessOK)
	assert.Empty(t, accs[1].AccessOK)
}
