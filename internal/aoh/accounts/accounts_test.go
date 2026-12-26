package accounts_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

const (
	primary  = "host-a"
	aoh      = "host-b"
	baseline = "base-1"
)

var (
	wsKey = peer.NewWorkspaceKey()
	atAOH = journal.ApplyHost{Self: aoh, Primary: primary}
)

type ring struct{ k peer.WorkspaceKey }

func (r ring) Key(epoch uint32) (peer.WorkspaceKey, bool) { return r.k, epoch == r.k.Epoch }

type heldFence struct{}

func (heldFence) HeldNow() bool        { return true }
func (heldFence) VoidAfter() time.Time { return time.Time{} }

func openDB(t *testing.T, role journal.Role) *sql.DB {
	t.Helper()
	d := db.OpenTestDB(t).DB
	d.SetMaxOpenConns(1)
	_, err := d.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = journal.InstallTriggers(context.Background(), d, role)
	require.NoError(t, err)
	return d
}

func exec(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err)
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(q, args...).Scan(&n))
	return n
}

func str(t *testing.T, d *sql.DB, q string, args ...any) string {
	t.Helper()
	var s string
	require.NoError(t, d.QueryRow(q, args...).Scan(&s))
	return s
}

// link is the primary's writer, the relay zone and the AOH's pull cursor.
type link struct {
	f      *memfake.Fake
	saver  journal.TransportSaver
	w      *journal.Writer
	cursor uint64
	next   uint64
}

func newLink(t *testing.T, p *sql.DB) *link {
	t.Helper()
	f := memfake.New(transport.KindRelay, time.Now)
	zone := transport.PeerZone("link-1")
	require.NoError(t, f.CreatePeerZone(t.Context(), zone))
	return &link{
		f:     f,
		saver: journal.TransportSaver{T: f, Zone: zone, Key: wsKey},
		w: &journal.Writer{DB: p, Host: primary, BaselineID: baseline, Epoch: 1, Role: journal.RolePrimary,
			Keys: accounts.Keys{WorkspaceKey: wsKey}, Fence: heldFence{}},
		next: 1,
	}
}

// ship packs and ships every change of the primary not shipped yet.
func (l *link) ship(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	bs, err := l.w.Pack(ctx, l.next)
	require.NoError(t, err)
	for _, b := range bs {
		require.NoError(t, l.w.Ship(ctx, l.saver, b.SeqFrom))
		l.next = b.SeqTo + 1
	}
}

// pull applies on the AOH what the relay holds past the cursor, in order;
// it returns the last result.
func (l *link) pull(t *testing.T, a *sql.DB, m journal.AccountMapper) journal.ApplyResult {
	t.Helper()
	ctx := context.Background()
	got, err := journal.Pull(ctx, l.f, l.saver.Zone, ring{wsKey}, aoh, l.cursor, nil)
	require.NoError(t, err)
	var res journal.ApplyResult
	for _, b := range got.Batches {
		res, err = journal.Apply(ctx, a, atAOH, b, m)
		require.NoError(t, err)
		if !res.Applied {
			return res
		}
	}
	l.cursor = got.Cursor
	return res
}

// signIn adds this host's Google and Slack accounts in the given order
// and verifies each against its provider identity.
func signIn(t *testing.T, d *sql.DB, google []string, slack [][2]string) {
	t.Helper()
	ctx := context.Background()
	for i, email := range google {
		id := int64(i + 1)
		exec(t, d, `INSERT INTO google_accounts (id, email) VALUES (?, ?)`, id, email)
		require.NoError(t, accounts.Verify(ctx, d, "google", id, email))
	}
	for i, tu := range slack {
		id := int64(i + 1)
		exec(t, d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (?, ?, ?)`, id, tu[0], ids(id, tu[1]))
		require.NoError(t, accounts.Verify(ctx, d, "slack", id, tu[0]+":"+tu[1]))
	}
}

// resolve is Mapper.Resolve through a write transaction, as Apply calls it.
func resolve(t *testing.T, d *sql.DB, source, key string) (int64, journal.AccountState) {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	id, st, err := accounts.Mapper{}.Resolve(context.Background(), tx, source, key)
	require.NoError(t, err)
	return id, st
}

func ids(acct int64, raw string) string { return fmt.Sprintf("%d:%s", acct, raw) }

// Two Google and two Slack accounts signed in, in opposite orders, on the
// two hosts: the seed (the first ship) and the incremental batches land on
// the right local rows, with the namespaced Slack ids rewritten.
func TestAOHAccountMapReversedSignInOrder(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com", "bob@example.com"}, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	signIn(t, a, []string{"bob@example.com", "alice@example.com"}, [][2]string{{"T2", "UB"}, {"T1", "UA"}})
	l := newLink(t, p)
	m := accounts.Mapper{}

	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm-alice', 'a'), (2, 'm-bob', 'b')`)
	exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi'), ('2:C9', '1700000000.000200', '2:UB', 'yo')`)
	exec(t, p, `INSERT INTO ideas_extraction_windows (source, account_id, window_key, from_value, to_value, reached_value) VALUES
		('gmail', 1, 'w', '1', '2', '1'), ('gmail', 2, 'w', '1', '2', '1')`)
	l.ship(t)
	require.True(t, l.pull(t, a, m).Applied)
	assert.Equal(t, "m-alice", str(t, a, `SELECT id FROM gmail_messages WHERE account_id = 2`), "alice is the AOH's account 2")
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM ideas_extraction_windows`))
	assert.Equal(t, "m-bob", str(t, a, `SELECT id FROM gmail_messages WHERE account_id = 1`))
	assert.Equal(t, "2:UA", str(t, a, `SELECT user_id FROM messages WHERE channel_id = '2:C1'`), "T1 is the AOH's Slack account 2")
	assert.Equal(t, "1:UB", str(t, a, `SELECT user_id FROM messages WHERE channel_id = '1:C9'`))

	// Incremental: an edit and a new row of each account.
	exec(t, p, `UPDATE gmail_messages SET subject = 'a2' WHERE account_id = 1 AND id = 'm-alice'`)
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (2, 'm-bob-2', 'b2')`)
	exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000001.000100', '1:UA', 'again')`)
	// A delete carries only its natural key: the key's own source column
	// names the account's source.
	exec(t, p, `DELETE FROM ideas_extraction_windows WHERE source = 'gmail' AND account_id = 1`)
	l.ship(t)
	require.True(t, l.pull(t, a, m).Applied)
	assert.Equal(t, 1, count(t, a, `SELECT account_id FROM ideas_extraction_windows`), "alice's window (the AOH's account 2) went, bob's stays")
	assert.Equal(t, "a2", str(t, a, `SELECT subject FROM gmail_messages WHERE account_id = 2 AND id = 'm-alice'`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM gmail_messages WHERE account_id = 1 AND id = 'm-bob-2'`))
	assert.Equal(t, 2, count(t, a, `SELECT COUNT(*) FROM messages WHERE channel_id = '2:C1' AND user_id = '2:UA'`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM messages WHERE channel_id LIKE '1:C1'`), "nothing on the wrong account")
}

// An account the primary ships that the AOH has not verified: the batch
// waits, applied_seq stays, StalledAccounts names it (display form, no
// secret). A restart keeps the map (a fresh Mapper over the same
// database); once the account is verified the batch applies and the stall
// clears.
func TestAOHUnmappedAccountStallIsReported(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com"}, nil)
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (4, 'alice@example.com')`) // signed in, not verified
	l := newLink(t, p)

	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	l.ship(t)
	assert.Equal(t, journal.WaitUnmappedAccount, l.pull(t, a, accounts.Mapper{}).Waiting)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_applied`), "applied_seq unchanged")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM gmail_messages`))
	stalled, err := accounts.StalledAccounts(context.Background(), a)
	require.NoError(t, err)
	assert.Equal(t, []string{"google alice@example.com"}, stalled)

	require.NoError(t, accounts.Verify(context.Background(), a, "google", 4, "alice@example.com"))
	stalled, err = accounts.StalledAccounts(context.Background(), a)
	require.NoError(t, err)
	assert.Empty(t, stalled, "verified: no longer stalled")
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied, "a restarted mapper reads the same map")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM gmail_messages WHERE account_id = 4`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_account_stall`))
}

// A row that references an account with no verified key yet is held back
// on the writer, like a row of that account: no record ever goes out with
// a directory missing a key. Once the account is verified it ships and
// applies.
func TestAOHUnkeyedReferenceHeldUntilVerified(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	exec(t, p, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UA')`) // never verified
	signIn(t, a, nil, [][2]string{{"T1", "UA"}})
	l := newLink(t, p)
	exec(t, p, `INSERT INTO tracks (id, text, owner_user_id) VALUES (1, 't', '1:UA')`)
	l.ship(t)
	assert.Equal(t, uint64(1), l.next, "nothing packed while the referenced account has no key")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_log WHERE tbl = 'tracks' AND shipped_seq IS NULL`), "the row waits unpacked")

	require.NoError(t, accounts.Verify(context.Background(), p, "slack", 1, "T1:UA"))
	l.ship(t)
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
	assert.Equal(t, "1:UA", str(t, a, `SELECT owner_user_id FROM tracks WHERE id = 1`))
	stalled, err := accounts.StalledAccounts(context.Background(), a)
	require.NoError(t, err)
	assert.Empty(t, stalled)
}

// An account removed on the AOH: its incoming rows are dropped with a
// note; the rest of the batch applies.
func TestAOHRemovedAccountRowsAreDropped(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com"}, [][2]string{{"T1", "UA"}})
	signIn(t, a, []string{"alice@example.com"}, [][2]string{{"T1", "UA"}})
	exec(t, a, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
	l := newLink(t, p)
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
	l.ship(t)
	res := l.pull(t, a, accounts.Mapper{})
	assert.True(t, res.Applied)
	assert.Equal(t, 1, res.Skipped)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM gmail_messages`))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM messages`))
}

// The projected watermarks land on the mapped account row, forward only;
// a token, auth or memory column is never projected.
func TestAOHCursorProjectionApplies(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	exec(t, a, `INSERT INTO google_accounts (id, email, gmail_last_internal_date) VALUES (2, 'alice@example.com', 100)`)
	exec(t, a, `INSERT INTO email_accounts (id, provider, email_address, host, port, last_uid, uidvalidity) VALUES (3, 'imap', 'a@example.com', 'imap.example.com', 993, 40, 7)`)
	project := func(source string, id int64, cols map[string]any) error {
		tx, err := a.Begin()
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		if err := accounts.ProjectCursors(tx, source, id, cols); err != nil {
			return err
		}
		return tx.Commit()
	}
	require.NoError(t, project("google", 2, map[string]any{"gmail_last_internal_date": 250.0}))
	require.NoError(t, project("google", 2, map[string]any{"gmail_last_internal_date": 120.0}))
	assert.Equal(t, 250, count(t, a, `SELECT CAST(gmail_last_internal_date AS INTEGER) FROM google_accounts WHERE id = 2`), "forward only")

	require.NoError(t, project("imap", 3, map[string]any{"last_uid": int64(55), "uidvalidity": int64(7)}))
	assert.Equal(t, 55, count(t, a, `SELECT last_uid FROM email_accounts WHERE id = 3`))
	require.NoError(t, project("imap", 3, map[string]any{"last_uid": int64(90), "uidvalidity": int64(8)}))
	assert.Equal(t, 55, count(t, a, `SELECT last_uid FROM email_accounts WHERE id = 3`), "another UIDVALIDITY's uid never applies")

	// A column that is no shipped watermark (a token, auth or memory
	// column, or one a newer writer added) is logged and dropped: the
	// rest of the row still applies, Apply never stops on it.
	for _, c := range []string{"memory_gmail_last_extracted_ts", "access_ok_at", "revoked_at", "client_id", "status"} {
		require.NoError(t, project("google", 2, map[string]any{c: "x", "gmail_last_internal_date": 300.0}), c)
		assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM google_accounts WHERE `+c+` = 'x'`), c)
	}
	assert.Equal(t, 300, count(t, a, `SELECT CAST(gmail_last_internal_date AS INTEGER) FROM google_accounts WHERE id = 2`))
}

// Verify refuses an identity the account row does not hold and an account
// removed here; one key maps one local account, and a re-verify of the
// row under another identity drops its old key.
func TestAOHVerifyChecksIdentity(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	ctx := context.Background()
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (1, 'Alice@Example.com')`)
	require.ErrorIs(t, accounts.Verify(ctx, a, "google", 1, "eve@example.com"), accounts.ErrIdentityMismatch)
	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "alice@example.com"))
	key, err := accounts.AccountKey(a, "google", 1)
	require.NoError(t, err)
	assert.Equal(t, "google:alice@example.com", key)
	id, st := resolve(t, a, "google", key)
	assert.Equal(t, journal.AccountMapped, st)
	assert.Equal(t, int64(1), id)

	exec(t, a, `UPDATE google_accounts SET email = 'carol@example.com' WHERE id = 1`)
	_, st = resolve(t, a, "google", key)
	assert.Equal(t, journal.AccountGone, st, "the row now holds another identity: the old key's account is gone here")
	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "carol@example.com"))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_account_map WHERE account_id = 1`), "the old key is unmapped")
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_account_seen WHERE account_source = 'google' AND key_hash = ?`, keyHash(t, a, key)), "its hash stays seen")
	_, st = resolve(t, a, "google", key)
	assert.Equal(t, journal.AccountGone, st)

	exec(t, a, `UPDATE google_accounts SET status = 'purged' WHERE id = 1`)
	require.ErrorIs(t, accounts.Verify(ctx, a, "google", 1, "carol@example.com"), accounts.ErrAccountGone)
}

// The keys both hosts derive for each source, and an ICS feed's key only
// through Verify (hashed, the feed URL never in it).
func TestAOHAccountKeyForms(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	exec(t, a, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (3, 'T1', '3:UA')`)
	exec(t, a, `INSERT INTO email_accounts (id, provider, email_address, host, port, folder) VALUES (1, 'imap', 'A@example.com', 'IMAP.example.com', 993, 'INBOX')`)
	exec(t, a, `INSERT INTO jira_accounts (id, cloud_id, owner_account_id) VALUES (1, 'cloud-1', 'acc-1')`)
	exec(t, a, `INSERT INTO linear_accounts (id, org_id, owner_user_id) VALUES (1, 'org-1', 'user-1')`)
	exec(t, a, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (1, 'caldav', 'a', 'https://dav.example.com/'), (2, 'ics', '', ''),
		(3, 'caldav', 'bob@example.com', 'https://bob:hunter2@DAV.example.com/dav/bob@example.com/?token=s3cret#frag'),
		(4, 'caldav', '', 'https://dav.example.com/')`)
	for _, c := range []struct {
		source string
		id     int64
		want   string
	}{
		{"slack", 3, "slack:T1:UA"},
		{"imap", 1, "imap:imap:imap.example.com:993:a@example.com:INBOX"},
		{"jira", 1, "jira:cloud-1:acc-1"},
		{"linear", 1, "linear:org-1:user-1"},
		{"calendar", 1, "calendar:caldav:a@https://dav.example.com"},
		// URL userinfo, query and fragment never reach the key; the
		// user is escaped, so the first "@" ends it.
		{"calendar", 3, "calendar:caldav:bob%40example.com@https://dav.example.com/dav/bob@example.com"},
	} {
		got, err := accounts.AccountKey(a, c.source, c.id)
		require.NoError(t, err, c.source)
		assert.Equal(t, c.want, got)
	}
	_, err := accounts.AccountKey(a, "calendar", 2)
	require.ErrorIs(t, err, accounts.ErrNoIdentity)
	_, err = accounts.AccountKey(a, "calendar", 4)
	require.ErrorIs(t, err, accounts.ErrNoIdentity, "a CalDAV account with no username has no key")
	// An incomplete CalDAV row is refused, never taken for an ICS feed: ICS
	// is decided by the provider alone.
	require.ErrorIs(t, accounts.Verify(context.Background(), a, "calendar", 4, "https://dav.example.com/x.ics"), accounts.ErrNoIdentity)
	require.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_account_map WHERE account_source = 'calendar' AND account_id = 4`))
	require.NoError(t, accounts.Verify(context.Background(), a, "calendar", 2, "https://feeds.example.com/secret-token.ics"))
	key, _, ok, err := accounts.Keys{WorkspaceKey: wsKey}.Key(context.Background(), a, "calendar", 2)
	require.NoError(t, err)
	require.True(t, ok)
	assert.NotContains(t, key, "secret-token")
	_, err = accounts.AccountKey(a, "google", 99)
	require.ErrorIs(t, err, accounts.ErrNoAccount)
}

// keyHash is a key's hash as d's handback_account_seen holds it: an
// HMAC-SHA256 under d's own host secret (handback_host_secret).
func keyHash(t *testing.T, d *sql.DB, key string) string {
	t.Helper()
	var secret []byte
	require.NoError(t, d.QueryRow(`SELECT secret FROM handback_host_secret WHERE id = 1`).Scan(&secret))
	m := hmac.New(sha256.New, secret)
	m.Write([]byte(key))
	return hex.EncodeToString(m.Sum(nil))
}

// purge runs every step of an account purge of source/id on d, as the
// purge runner does, and marks the account purged.
func purge(t *testing.T, d *sql.DB, source string, id int64) {
	t.Helper()
	wd := &db.DB{DB: d}
	steps, err := wd.PurgeSteps(source, id)
	require.NoError(t, err)
	for _, st := range steps {
		for {
			n, err := wd.RunPurgeStep(context.Background(), st, 100)
			require.NoError(t, err, st.Name)
			if n == 0 {
				break
			}
		}
	}
	exec(t, d, `UPDATE `+source+`_accounts SET status = 'purged' WHERE id = ?`, id)
}

// An account mapped on the AOH and then purged there: the purge keeps
// nothing of it, but Verify recorded the hash of its key once
// (handback_account_seen), so the primary's rows of it are dropped with a
// note (applied_seq moves on), never waited on; the rest applies. A
// re-login (a new row verified under the same identity) maps the key
// again and the next rows apply to it.
func TestAOHPurgedAccountDropsThenReloginApplies(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com"}, [][2]string{{"T1", "UA"}})
	signIn(t, a, []string{"alice@example.com"}, [][2]string{{"T1", "UA"}})
	l := newLink(t, p)
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	l.ship(t)
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)

	purge(t, a, "google", 1)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_account_map WHERE account_source = 'google'`))
	// The purge keeps nothing attributable: only the key's hash is left,
	// no plaintext key and no local account id anywhere in the AOH tables.
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM handback_account_seen WHERE account_source = 'google' AND key_hash = ?`, keyHash(t, a, "google:alice@example.com")))
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_account_seen WHERE key_hash LIKE '%alice%'`))
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm2', 's')`)
	exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
	l.ship(t)
	res := l.pull(t, a, accounts.Mapper{})
	assert.True(t, res.Applied, "dropped, not stalled")
	assert.Equal(t, 1, res.Skipped)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM gmail_messages`))
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM messages`))
	assert.Equal(t, 2, count(t, a, `SELECT applied_seq FROM handback_applied`), "applied_seq moved")
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM handback_account_stall`))

	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (2, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(context.Background(), a, "google", 2, "alice@example.com"))
	_, st := resolve(t, a, "google", "google:alice@example.com")
	assert.Equal(t, journal.AccountMapped, st, "re-login maps the key again")
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm3', 's')`)
	l.ship(t)
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM gmail_messages WHERE account_id = 2 AND id = 'm3'`))
}

// A Google account removed on the AOH by deleting its row (its map row
// stays): committed before Apply's transaction, its rows are dropped, not
// written and not waited on.
func TestAOHDeletedGoogleAccountRowsAreDropped(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com"}, nil)
	signIn(t, a, []string{"alice@example.com"}, nil)
	l := newLink(t, p)
	exec(t, p, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	l.ship(t)
	exec(t, a, `DELETE FROM google_accounts WHERE id = 1`)
	res := l.pull(t, a, accounts.Mapper{})
	assert.True(t, res.Applied)
	assert.Equal(t, 1, res.Skipped)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM gmail_messages`))
}

// StalledAccounts names what still blocks Apply: a key never mapped and an
// unkeyed account; a key gone here (its rows are dropped) is left out.
func TestAOHStalledAccountsFollowApplyRules(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	signIn(t, a, []string{"alice@example.com"}, nil)
	purge(t, a, "google", 1)
	exec(t, a, `INSERT INTO handback_account_stall (account_key, account_source, writer_host) VALUES
		('google:alice@example.com', 'google', 'h'), ('google:bob@example.com', 'google', 'h'), ('unkeyed:slack:3', 'slack', 'h')`)
	stalled, err := accounts.StalledAccounts(context.Background(), a)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"google bob@example.com", "slack account with no key on the other host"}, stalled)
}

// A CalDAV calendar signed in as account 1 on the primary and account 3
// on the AOH: the calendar's and the event's ids, and the event's
// calendar_id, all name the AOH's account.
func TestAOHCalDAVEventCalendarIDRewritten(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	ctx := context.Background()
	for _, h := range []struct {
		d  *sql.DB
		id int64
	}{{p, 1}, {a, 3}} {
		exec(t, h.d, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (?, 'caldav', 'a', 'https://dav.example.com')`, h.id)
		require.NoError(t, accounts.Verify(ctx, h.d, "calendar", h.id, "caldav:a@https://dav.example.com"))
	}
	l := newLink(t, p)
	exec(t, p, `INSERT INTO calendar_calendars (id, name) VALUES ('caldav:1:work', 'Work')`)
	exec(t, p, `INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES ('caldav:1:work:ev1', 'caldav:1:work', '2026-01-01T10:00:00Z', '2026-01-01T11:00:00Z')`)
	l.ship(t)
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM calendar_calendars WHERE id = 'caldav:3:work'`))
	assert.Equal(t, "caldav:3:work", str(t, a, `SELECT calendar_id FROM calendar_events WHERE id = 'caldav:3:work:ev1'`))
}

// A Google event names its account only through its calendar: the record
// carries the event's owning account, so an event-only seq of an account
// not mapped on the receiver waits, and applies once it is verified there.
func TestAOHGoogleEventWaitsOnItsAccount(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	ctx := context.Background()
	signIn(t, p, []string{"alice@example.com"}, nil)
	exec(t, a, `INSERT INTO google_accounts (id, email) VALUES (1, 'alice@example.com')`) // signed in, not verified
	for _, d := range []*sql.DB{p, a} {
		exec(t, d, `INSERT INTO calendar_calendars (id, name, account_id) VALUES ('cal-a', 'Work', 1)`)
	}
	exec(t, p, `DELETE FROM handback_log WHERE tbl = 'calendar_calendars'`) // the calendar shipped earlier
	l := newLink(t, p)
	exec(t, p, `INSERT INTO calendar_events (id, calendar_id, start_time, end_time) VALUES ('ev1', 'cal-a', '2026-01-01T10:00:00Z', '2026-01-01T11:00:00Z')`)
	l.ship(t)
	assert.Equal(t, journal.WaitUnmappedAccount, l.pull(t, a, accounts.Mapper{}).Waiting)
	assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM calendar_events`))

	require.NoError(t, accounts.Verify(ctx, a, "google", 1, "alice@example.com"))
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
	assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM calendar_events WHERE id = 'ev1'`))
}

// Many accounts referenced by the rows of one record (tracks carry no
// account of their own, so they share one record): Pack measures the
// directory as it packs, so every record seals however many accounts it
// names.
func TestAOHManyAccountsDirectoryFits(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	var slack [][2]string
	for i := range 400 {
		slack = append(slack, [2]string{fmt.Sprintf("T%03d%s", i, strings.Repeat("X", 100)), "UA"})
	}
	signIn(t, p, nil, slack)
	signIn(t, a, nil, slack)
	l := newLink(t, p)
	for i := range slack {
		exec(t, p, `INSERT INTO tracks (id, text, owner_user_id) VALUES (?, 't', ?)`, i+1, ids(int64(i+1), "UA"))
	}
	l.ship(t)
	require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
	assert.Equal(t, len(slack), count(t, a, `SELECT COUNT(*) FROM tracks`))
}

// A key moved to another local row between Pack and Ship (an account
// removed and added again, then verified): Ship sends the directory Pack
// stored with the seq, so the packed rows go out under the key they were
// packed with and Ship never wedges; the next seqs, naming the new row,
// ship too. CalDAV (the old row deleted) and Slack (the old row removed:
// a track naming its user ships under the packed key; the old account's
// own message is withheld at Ship, its account gone, and the next Pack
// drops it).
func TestAOHKeyMovedBetweenPackAndShip(t *testing.T) {
	ctx := context.Background()
	t.Run("caldav", func(t *testing.T) {
		p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
		for _, h := range []struct {
			d  *sql.DB
			id int64
		}{{p, 1}, {a, 3}} {
			exec(t, h.d, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (?, 'caldav', 'a', 'https://dav.example.com')`, h.id)
			require.NoError(t, accounts.Verify(ctx, h.d, "calendar", h.id, "caldav:a@https://dav.example.com"))
		}
		l := newLink(t, p)
		exec(t, p, `INSERT INTO calendar_calendars (id, name) VALUES ('caldav:1:work', 'Work')`)
		bs, err := l.w.Pack(ctx, l.next)
		require.NoError(t, err)
		require.Len(t, bs, 1)

		exec(t, p, `DELETE FROM calendar_accounts WHERE id = 1`)
		exec(t, p, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (2, 'caldav', 'a', 'https://dav.example.com')`)
		require.NoError(t, accounts.Verify(ctx, p, "calendar", 2, "caldav:a@https://dav.example.com"))

		require.NoError(t, l.w.Ship(ctx, l.saver, bs[0].SeqFrom), "the packed key ships")
		l.next = bs[0].SeqTo + 1
		require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
		assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM calendar_calendars WHERE id = 'caldav:3:work'`))

		exec(t, p, `INSERT INTO calendar_calendars (id, name) VALUES ('caldav:2:home', 'Home')`)
		l.ship(t)
		require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
		assert.Equal(t, 1, count(t, a, `SELECT COUNT(*) FROM calendar_calendars WHERE id = 'caldav:3:home'`))
	})
	t.Run("slack", func(t *testing.T) {
		p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
		signIn(t, p, nil, [][2]string{{"T1", "UA"}})
		signIn(t, a, nil, [][2]string{{"T1", "UA"}})
		l := newLink(t, p)
		exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
		exec(t, p, `INSERT INTO tracks (id, text, owner_user_id) VALUES (1, 't', '1:UA')`)
		bs, err := l.w.Pack(ctx, l.next)
		require.NoError(t, err)
		require.Len(t, bs, 1)

		exec(t, p, `UPDATE slack_accounts SET status = 'removed' WHERE id = 1`)
		exec(t, p, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (2, 'T1', '2:UA')`)
		require.NoError(t, accounts.Verify(ctx, p, "slack", 2, "T1:UA"))

		require.NoError(t, l.w.Ship(ctx, l.saver, bs[0].SeqFrom), "the packed key ships")
		l.next = bs[0].SeqTo + 1
		require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
		assert.Equal(t, "1:UA", str(t, a, `SELECT owner_user_id FROM tracks WHERE id = 1`))
		assert.Zero(t, count(t, a, `SELECT COUNT(*) FROM messages`), "the removed account's own row is withheld")

		exec(t, p, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('2:C1', '1700000001.000100', '2:UA', 'again')`)
		l.ship(t)
		require.True(t, l.pull(t, a, accounts.Mapper{}).Applied)
		assert.Equal(t, "again", str(t, a, `SELECT text FROM messages WHERE channel_id = '1:C1'`))
		assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_log WHERE account_id = 1 AND account_source = 'slack'`), "dropped from the log")
	})
}

// A row is dropped only for its own account: a briefing whose team pulse
// names an account gone (purged on the receiver, or on the writer, which
// ships it marked gone) applies, with that entry removed and the others
// mapped.
func TestAOHGoneReferenceRemovedNotRowDropped(t *testing.T) {
	for _, where := range []string{"receiver", "writer"} {
		t.Run(where, func(t *testing.T) {
			p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
			signIn(t, p, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
			signIn(t, a, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
			gone := a
			if where == "writer" {
				gone = p
			}
			purge(t, gone, "slack", 2)
			l := newLink(t, p)
			exec(t, p, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('1:UA', '2026-12-01', ?)`,
				`[{"user_id":"2:UB","note":"x"},{"user_id":"1:UC","note":"y"}]`)
			l.ship(t)
			res := l.pull(t, a, accounts.Mapper{})
			require.True(t, res.Applied)
			assert.Zero(t, res.Skipped)
			assert.JSONEq(t, `[{"user_id":"1:UC","note":"y"}]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '1:UA'`))
		})
	}
}

// A purge on the writer between Pack and Ship strips the account from the
// stored directories: its entry stays, marked gone with no key, so no
// identity of the purged account is left in the seq, and the seq still
// ships; the receiver removes the reference as for any gone account.
func TestAOHPurgeStripsStoredDirectory(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	signIn(t, a, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	l := newLink(t, p)
	exec(t, p, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('1:UA', '2026-12-01', ?)`,
		`[{"user_id":"2:UB","note":"x"},{"user_id":"1:UC","note":"y"}]`)
	bs, err := l.w.Pack(context.Background(), l.next)
	require.NoError(t, err)
	require.Len(t, bs, 1)
	require.Positive(t, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%T2:UB%'`))

	purge(t, p, "slack", 2)
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%T2%' OR accounts LIKE '%UB%'`), "no identity of the purged account left")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory, json_each(accounts) e
		WHERE json_extract(e.value, '$.source') = 'slack' AND json_extract(e.value, '$.id') = 2 AND json_extract(e.value, '$.gone') = 1`))

	require.NoError(t, l.w.Ship(context.Background(), l.saver, bs[0].SeqFrom))
	l.next = bs[0].SeqTo + 1
	res := l.pull(t, a, accounts.Mapper{})
	require.True(t, res.Applied)
	assert.Zero(t, res.Skipped)
	assert.JSONEq(t, `[{"user_id":"1:UC","note":"y"}]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '1:UA'`))
}

// The seen hashes are keyed by each host's own secret: the same account
// key verified on two hosts is stored as two unrelated values, neither
// its plain sha256, and a purged account still resolves Gone.
func TestAOHSeenHashIsKeyedPerHost(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, []string{"alice@example.com"}, nil)
	signIn(t, a, []string{"alice@example.com"}, nil)
	hp := str(t, p, `SELECT key_hash FROM handback_account_seen WHERE account_source = 'google'`)
	ha := str(t, a, `SELECT key_hash FROM handback_account_seen WHERE account_source = 'google'`)
	assert.NotEqual(t, hp, ha)
	plain := sha256.Sum256([]byte("google:alice@example.com"))
	assert.NotEqual(t, hex.EncodeToString(plain[:]), ha)
	assert.Equal(t, keyHash(t, a, "google:alice@example.com"), ha)

	purge(t, a, "google", 1)
	_, st := resolve(t, a, "google", "google:alice@example.com")
	assert.Equal(t, journal.AccountGone, st)
	_, st = resolve(t, a, "google", "google:bob@example.com")
	assert.Equal(t, journal.AccountUnmapped, st)
}

// A reference to a removed local account Y whose identity was signed in
// again as a live account X (Verify moved the key to X) ships Y's entry
// with that key, not as gone: the receiver maps it to its own account of
// that identity and keeps the reference.
func TestAOHReferenceToReAddedIdentityShipsKey(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	signIn(t, a, nil, [][2]string{{"T2", "UB"}, {"T1", "UA"}})
	exec(t, p, `UPDATE slack_accounts SET status = 'removed' WHERE id = 2`)
	exec(t, p, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (3, 'T2', ?)`, ids(3, "UB"))
	require.NoError(t, accounts.Verify(context.Background(), p, "slack", 3, "T2:UB"))

	l := newLink(t, p)
	exec(t, p, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('1:UA', '2026-12-01', ?)`,
		`[{"user_id":"2:UB","note":"x"},{"user_id":"1:UC","note":"y"}]`)
	bs, err := l.w.Pack(context.Background(), l.next)
	require.NoError(t, err)
	require.Len(t, bs, 1)
	key, err := accounts.AccountKey(p, "slack", 3)
	require.NoError(t, err)
	assert.Equal(t, key, str(t, p, `SELECT json_extract(e.value, '$.key') FROM handback_batch_directory, json_each(accounts) e
		WHERE json_extract(e.value, '$.source') = 'slack' AND json_extract(e.value, '$.id') = 2`))

	require.NoError(t, l.w.Ship(context.Background(), l.saver, bs[0].SeqFrom))
	l.next = bs[0].SeqTo + 1
	res := l.pull(t, a, accounts.Mapper{})
	require.True(t, res.Applied)
	assert.Zero(t, res.Skipped)
	assert.JSONEq(t, `[{"user_id":"1:UB","note":"x"},{"user_id":"2:UC","note":"y"}]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '2:UA'`))
}

// An entry stored under a removed account Y but carrying the key of the
// live account X that holds Y's identity now (movedKey) records X as its
// backing account (via); a purge of X strips it too, so no key of X stays
// in a packed seq, and the seq ships Y's entry gone.
func TestAOHPurgeStripsAliasEntry(t *testing.T) {
	p, a := openDB(t, journal.RolePrimary), openDB(t, journal.RoleAOH)
	signIn(t, p, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	signIn(t, a, nil, [][2]string{{"T1", "UA"}, {"T2", "UB"}})
	exec(t, p, `UPDATE slack_accounts SET status = 'removed' WHERE id = 2`)
	exec(t, p, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (3, 'T2', ?)`, ids(3, "UB"))
	require.NoError(t, accounts.Verify(context.Background(), p, "slack", 3, "T2:UB"))

	l := newLink(t, p)
	exec(t, p, `INSERT INTO briefings (user_id, date, team_pulse) VALUES ('1:UA', '2026-12-01', ?)`,
		`[{"user_id":"2:UB","note":"x"},{"user_id":"1:UC","note":"y"}]`)
	bs, err := l.w.Pack(context.Background(), l.next)
	require.NoError(t, err)
	require.Len(t, bs, 1)
	require.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory, json_each(accounts) e
		WHERE json_extract(e.value, '$.id') = 2 AND json_extract(e.value, '$.via') = 3`))

	purge(t, p, "slack", 3)
	assert.Zero(t, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory WHERE accounts LIKE '%T2%' OR accounts LIKE '%UB%'`), "no identity of the purged account left")
	assert.Equal(t, 1, count(t, p, `SELECT COUNT(*) FROM handback_batch_directory, json_each(accounts) e
		WHERE json_extract(e.value, '$.id') = 2 AND json_extract(e.value, '$.gone') = 1 AND json_extract(e.value, '$.via') IS NULL`))

	require.NoError(t, l.w.Ship(context.Background(), l.saver, bs[0].SeqFrom))
	l.next = bs[0].SeqTo + 1
	res := l.pull(t, a, accounts.Mapper{})
	require.True(t, res.Applied)
	assert.JSONEq(t, `[{"user_id":"1:UC","note":"y"}]`, str(t, a, `SELECT team_pulse FROM briefings WHERE user_id = '1:UA'`))
}

// VerifyOwn maps every account the host holds with an identity, and skips
// one without (an ICS feed, a half-set-up row) or removed.
func TestAOHVerifyOwnMapsEveryOwnAccount(t *testing.T) {
	p := openDB(t, journal.RolePrimary)
	ctx := context.Background()
	exec(t, p, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (3, 'T1', '3:UA'), (4, 'T2', '')`)
	exec(t, p, `INSERT INTO google_accounts (id, email) VALUES (1, 'a@example.com'), (2, 'b@example.com')`)
	exec(t, p, `UPDATE google_accounts SET status = 'removed' WHERE id = 2`)
	exec(t, p, `INSERT INTO calendar_accounts (id, provider, username, url) VALUES (1, 'ics', '', '')`)
	exec(t, p, `INSERT INTO jira_accounts (id, cloud_id, owner_account_id) VALUES (1, 'cloud-1', 'acc-1')`)
	n, err := accounts.VerifyOwn(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	assert.Equal(t, "google:1,jira:1,slack:3", str(t, p, `SELECT group_concat(x) FROM (SELECT account_source || ':' || account_id AS x FROM handback_account_map ORDER BY x)`))
	// Again: the same map, nothing added.
	_, err = accounts.VerifyOwn(ctx, p)
	require.NoError(t, err)
	assert.Equal(t, 3, count(t, p, `SELECT COUNT(*) FROM handback_account_map`))
}

// curRing is a ring whose current key the test turns (peer.KeyStore's
// Current).
type curRing struct{ k *peer.WorkspaceKey }

func (r curRing) Current() (peer.WorkspaceKey, bool) {
	if r.k == nil {
		return peer.WorkspaceKey{}, false
	}
	return *r.k, true
}

// Task 34: a rotation while the runner runs moves new tags to the new
// epoch, so an epoch dropped later names no record still shipped.
func TestAOHAccountTagFollowsTheCurrentKey(t *testing.T) {
	a := openDB(t, journal.RoleAOH)
	exec(t, a, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UA')`)
	require.NoError(t, accounts.Verify(context.Background(), a, "slack", 1, "T1:UA"))
	cur := wsKey
	keys := accounts.Keys{WorkspaceKey: wsKey, Ring: curRing{&cur}}
	before, ok, err := keys.Tag(context.Background(), a, "slack", 1)
	require.NoError(t, err)
	require.True(t, ok)
	key, _, ok, err := keys.Key(context.Background(), a, "slack", 1)
	require.NoError(t, err)
	require.True(t, ok)
	cur = peer.NewWorkspaceKey()
	cur.Epoch = wsKey.Epoch + 1
	after, _, err := keys.Tag(context.Background(), a, "slack", 1)
	require.NoError(t, err)
	assert.NotEqual(t, before, after)
	gen := count(t, a, `SELECT generation FROM handback_account_map WHERE account_source = 'slack' AND account_id = 1`)
	assert.Equal(t, peer.AcctTag(cur, key, gen), after, "tagged under the ring's current key")
	empty, _, _ := accounts.Keys{WorkspaceKey: wsKey, Ring: curRing{}}.Tag(context.Background(), a, "slack", 1)
	assert.Equal(t, before, empty, "an empty ring falls back to WorkspaceKey")
}
