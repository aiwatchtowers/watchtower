package purge_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/accounts"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/purge"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/transport/memfake"
)

const (
	hostA    = "host-a" // the primary
	hostB    = "host-b" // the always-on host
	baseline = "base-1"
	keyX     = "google:alice@example.com"
)

var wsKey = peer.NewWorkspaceKey()

// keyRing is a host's workspace key ring: the epochs it holds, the last
// one current.
type keyRing struct{ keys []peer.WorkspaceKey }

func (r *keyRing) Key(epoch uint32) (peer.WorkspaceKey, bool) {
	for _, k := range r.keys {
		if k.Epoch == epoch {
			return k, true
		}
	}
	return peer.WorkspaceKey{}, false
}

func (r *keyRing) Current() (peer.WorkspaceKey, bool) {
	if len(r.keys) == 0 {
		return peer.WorkspaceKey{}, false
	}
	return r.keys[len(r.keys)-1], true
}

func (r *keyRing) Epochs() []peer.EpochInfo {
	out := make([]peer.EpochInfo, len(r.keys))
	for i, k := range r.keys {
		out[i] = peer.EpochInfo{Epoch: k.Epoch}
	}
	return out
}

type heldFence struct{}

func (heldFence) HeldNow() bool        { return true }
func (heldFence) VoidAfter() time.Time { return time.Time{} }

// node is one linked host: its database, journal writer, key ring and
// purge runner, over the shared relay zone.
type node struct {
	id     string
	d      *sql.DB
	keys   *keyRing
	w      *journal.Writer
	p      *purge.Purger
	next   uint64
	cursor uint64
}

type world struct {
	f    *memfake.Fake
	zone string
	a, b *node
}

func newWorld(t *testing.T) *world {
	t.Helper()
	f := memfake.New(transport.KindRelay, time.Now)
	zone := transport.PeerZone("link-1")
	require.NoError(t, f.CreatePeerZone(t.Context(), zone))
	w := &world{f: f, zone: zone}
	w.a = w.newNode(t, hostA, journal.RolePrimary)
	w.b = w.newNode(t, hostB, journal.RoleAOH)
	return w
}

func (w *world) newNode(t *testing.T, id string, role journal.Role) *node {
	t.Helper()
	d := db.OpenTestDB(t).DB
	d.SetMaxOpenConns(1)
	_, err := d.Exec("PRAGMA foreign_keys = OFF")
	require.NoError(t, err)
	_, err = journal.InstallTriggers(t.Context(), d, role)
	require.NoError(t, err)
	n := &node{id: id, d: d, keys: &keyRing{keys: []peer.WorkspaceKey{wsKey}}, next: 1}
	n.w = &journal.Writer{DB: d, Host: id, BaselineID: baseline, Epoch: 1, Role: role,
		Keys: accounts.Keys{WorkspaceKey: wsKey}, Fence: heldFence{}}
	n.p = w.purger(n)
	return n
}

func (w *world) purger(n *node) *purge.Purger {
	return purge.New(purge.Config{DB: n.d, Keys: n.keys, Zone: w.zone, Self: n.id})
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

// signIn adds Google account 1 (alice, account X) and Slack account 1
// (account Y) and verifies both.
func signIn(t *testing.T, d *sql.DB) {
	t.Helper()
	exec(t, d, `INSERT INTO google_accounts (id, email) VALUES (1, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(t.Context(), d, "google", 1, "alice@example.com"))
	exec(t, d, `INSERT INTO slack_accounts (id, team_id, current_user_id) VALUES (1, 'T1', '1:UA')`)
	require.NoError(t, accounts.Verify(t.Context(), d, "slack", 1, "T1:UA"))
}

// ship packs and ships every change of n not shipped yet.
func (w *world) ship(t *testing.T, n *node) {
	t.Helper()
	ctx := t.Context()
	bs, err := n.w.Pack(ctx, n.next)
	require.NoError(t, err)
	k, _ := n.keys.Current()
	saver := journal.TransportSaver{T: w.f, Zone: w.zone, Key: k}
	for _, b := range bs {
		require.NoError(t, n.w.Ship(ctx, saver, b.SeqFrom))
		n.next = b.SeqTo + 1
	}
}

// pull applies on n the peer's complete batches past its cursor.
func (w *world) pull(t *testing.T, n *node) journal.ApplyResult {
	t.Helper()
	ctx := t.Context()
	got, err := journal.Pull(ctx, w.f, w.zone, n.keys, n.id, n.cursor, nil)
	require.NoError(t, err)
	var res journal.ApplyResult
	for _, b := range got.Batches {
		res, err = journal.Apply(ctx, n.d, journal.ApplyHost{Self: n.id, Primary: hostA}, b, accounts.Mapper{})
		require.NoError(t, err)
		if !res.Applied {
			return res
		}
	}
	n.cursor = got.Cursor
	return res
}

// live is the zone's live record names.
func (w *world) live(t *testing.T) map[string]uint64 {
	t.Helper()
	out := map[string]uint64{}
	var since uint64
	for {
		b, err := w.f.Changes(t.Context(), w.zone, since)
		require.NoError(t, err)
		for _, s := range b.Changed {
			out[s.Name] = s.RecordSeq
		}
		for _, name := range b.Deleted {
			delete(out, name)
		}
		if !b.More || b.NewSeq == since {
			return out
		}
		since = b.NewSeq
	}
}

// journalWithTag counts the live jr/ records whose name ends in tag.
func (w *world) journalWithTag(t *testing.T, tag string) int {
	t.Helper()
	n := 0
	for name := range w.live(t) {
		if strings.HasPrefix(name, peer.JournalPrefix) && strings.HasSuffix(name, "/"+tag) {
			n++
		}
	}
	return n
}

// view is the host runner's cleaner view: the zone's non-jr names.
func (w *world) view(t *testing.T) host.View {
	t.Helper()
	recs := map[string]uint64{}
	for name, seq := range w.live(t) {
		if !strings.HasPrefix(name, peer.JournalPrefix) {
			recs[name] = seq
		}
	}
	return host.View{Records: recs, T: w.f, Zone: w.zone}
}

// tick is one runner tick of n as far as the purge goes: Tick, then Clean.
func (w *world) tick(t *testing.T, n *node) {
	t.Helper()
	require.NoError(t, n.p.Tick(t.Context(), w.f))
	require.NoError(t, n.p.Clean(t.Context(), w.view(t)))
}

// runPurge runs every step of an account purge of source/id on d, as the
// purge runner does, and marks the account purged.
func runPurge(t *testing.T, d *sql.DB, source string, id int64) {
	t.Helper()
	wd := &db.DB{DB: d}
	steps, err := wd.PurgeSteps(source, id)
	require.NoError(t, err)
	for _, st := range steps {
		for {
			n, err := wd.RunPurgeStep(t.Context(), st, 100)
			require.NoError(t, err, st.Name)
			if n == 0 {
				break
			}
		}
	}
	exec(t, d, `UPDATE `+source+`_accounts SET status = 'purged' WHERE id = ?`, id)
}

func tagX(gen int) string { return peer.AcctTag(wsKey, keyX, gen) }

func purgeRecord(gen int, h string) string { return purge.RecordName(tagX(gen), h) }

// Both hosts shipped records of X and A shipped Y's; A purges X: after
// A's tick no journal record of X is left on the relay, from either host,
// and Y's still applies on B.
func TestAOHPurgeDeletesRelayCopies(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.a)
	exec(t, w.b.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm2', 's')`)
	w.ship(t, w.b)
	exec(t, w.a.d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
	w.ship(t, w.a)
	require.Equal(t, 2, w.journalWithTag(t, tagX(1)), "one record of X from each host")

	runPurge(t, w.a.d, "google", 1)
	w.tick(t, w.a)

	assert.Zero(t, w.journalWithTag(t, tagX(1)), "no copy of X left, either host's")
	assert.Contains(t, w.live(t), purgeRecord(1, hostA), "the purge record stays (rotation request)")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`), "done rows go")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_pending`))

	// A's seq 1 (X only) went from the relay whole, so B waits on the gap
	// until its resend ask has A ship the seq again: the purge took X's
	// packed rows, so the resent record carries none of X.
	assert.Equal(t, journal.WaitGap, w.pull(t, w.b).Waiting)
	k, _ := w.a.keys.Current()
	require.NoError(t, w.a.w.Ship(t.Context(), journal.TransportSaver{T: w.f, Zone: w.zone, Key: k}, 1))
	require.True(t, w.pull(t, w.b).Applied)
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM messages WHERE text = 'hi'`), "Y still applies on B")
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM gmail_messages WHERE id = 'm1'`), "nothing of A's X reaches B")
}

// The relay is down when A purges X: the purge finishes here anyway, the
// queue survives a new runner on the same database, and once the relay is
// back the purge record and the delete land.
func TestAOHPurgeDeleteRetriedAfterRelayDown(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.a)

	w.f.SetAvailable(false)
	runPurge(t, w.a.d, "google", 1)
	require.ErrorIs(t, w.a.p.Tick(t.Context(), w.f), transport.ErrUnavailable)
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_account_map WHERE account_source = 'google'`), "the local purge finished")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM gmail_messages`))
	assert.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE record_saved = 0 AND deleted = 0`))

	w.a.p = w.purger(w.a) // a restart: a new runner over the same database
	w.f.SetAvailable(true)
	w.tick(t, w.a)
	assert.Zero(t, w.journalWithTag(t, tagX(1)))
	assert.Contains(t, w.live(t), purgeRecord(1, hostA))
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`))
}

// B reads A's purge record of X: it deletes its own copies by tag, drops
// X's rows it has not shipped, and its next records of X carry a new tag.
func TestAOHPeerPurgeRecordBumpsGeneration(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	exec(t, w.b.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.b)
	exec(t, w.b.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm2', 's')`)
	require.Positive(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_log WHERE account_source = 'google'`))

	runPurge(t, w.a.d, "google", 1)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	// B's record of X went with A's delete (the tags match); B's handling
	// queues its own tags again for the delete it cannot see.
	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_log WHERE account_source = 'google'`), "X's unshipped rows dropped")
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, purgeRecord(1, hostA)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE origin = 'peer' AND tag = ?`, tagX(1)))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
	require.NoError(t, w.b.p.Tick(t.Context(), w.f))
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay`))

	exec(t, w.b.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm3', 's')`)
	w.ship(t, w.b)
	assert.Zero(t, w.journalWithTag(t, tagX(1)))
	assert.Equal(t, 1, w.journalWithTag(t, tagX(2)), "B's next record of X carries the new tag")

	// Handled once: a later pass leaves everything as it is.
	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
}

// A purge stopped before its map step captures nothing: no pending row,
// nothing queued.
func TestAOHPurgeGivenUpCapturesNothing(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	wd := &db.DB{DB: w.a.d}
	steps, err := wd.PurgeSteps("google", 1)
	require.NoError(t, err)
	ran := 0
	for _, st := range steps {
		if strings.Contains(st.SQL, "handback_account_map") {
			break // the purge is given up before its map step
		}
		_, err := wd.RunPurgeStep(t.Context(), st, 100)
		require.NoError(t, err, st.Name)
		ran++
	}
	require.Positive(t, ran)
	require.Less(t, ran, len(steps), "the map step is a step of the purge")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_pending`))
	w.tick(t, w.a)
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`))
	assert.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_account_map WHERE account_source = 'google'`))
}

// The delete fails; X signs in again and ships under the new generation;
// the retried delete removes the old generation's records only, and the
// journal keeps applying on the peer.
func TestAOHPurgeRetryKeepsNewGeneration(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.a)
	w.pull(t, w.b)

	runPurge(t, w.a.d, "google", 1)
	w.f.FailNext("delete_by_tag", transport.ErrUnavailable)
	require.Error(t, w.a.p.Tick(t.Context(), w.f))
	require.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE record_saved = 1 AND deleted = 0`))

	exec(t, w.a.d, `INSERT INTO google_accounts (id, email) VALUES (2, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(t.Context(), w.a.d, "google", 2, "alice@example.com"))
	assert.Equal(t, 2, count(t, w.a.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (2, 'm3', 's')`)
	w.ship(t, w.a)
	require.Equal(t, 1, w.journalWithTag(t, tagX(1)))
	require.Equal(t, 1, w.journalWithTag(t, tagX(2)))

	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	assert.Zero(t, w.journalWithTag(t, tagX(1)), "the old generation's copies went")
	assert.Equal(t, 1, w.journalWithTag(t, tagX(2)), "the new generation's record stays")
	require.True(t, w.pull(t, w.b).Applied)
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM gmail_messages WHERE id = 'm3'`), "the journal keeps applying")
}

// After A purged X, B's later rows of X are dropped by A's apply (the
// seen hash), not applied and not waited on.
func TestAOHPurgedAccountRowsAreDropped(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	runPurge(t, w.a.d, "google", 1)
	exec(t, w.b.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.b)
	res := w.pull(t, w.a)
	assert.Equal(t, 1, res.Skipped)
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM gmail_messages`))
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_account_stall`))
}

// A conversion whose transaction fails keeps the pending row: the next
// tick converts it.
func TestAOHPurgeConversionKeepsPendingOnFailure(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	runPurge(t, w.a.d, "google", 1)
	require.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_pending`))
	exec(t, w.a.d, `ALTER TABLE handback_purge_relay RENAME TO handback_purge_relay_away`)
	require.Error(t, w.a.p.Tick(t.Context(), w.f))
	assert.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_pending`), "pending stays")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_generation`), "nothing of the failed conversion")

	exec(t, w.a.d, `ALTER TABLE handback_purge_relay_away RENAME TO handback_purge_relay`)
	w.tick(t, w.a)
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_pending`))
	assert.Equal(t, 2, count(t, w.a.d, `SELECT generation FROM handback_purge_generation WHERE account_source = 'google'`))
	assert.Contains(t, w.live(t), purgeRecord(1, hostA))
}

// The record was saved but its mark was lost (a crash between the save and
// the mark): the save again finds it there and counts it as saved.
func TestAOHPurgeRecordAlreadySavedCounts(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	runPurge(t, w.a.d, "google", 1)
	w.f.FailNext("delete_by_tag", transport.ErrUnavailable)
	require.Error(t, w.a.p.Tick(t.Context(), w.f))
	require.Contains(t, w.live(t), purgeRecord(1, hostA))
	exec(t, w.a.d, `UPDATE handback_purge_relay SET record_saved = 0`)

	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`))
}

// A purge record sealed under an epoch B does not hold yet stays
// unhandled; once B's ring has the epoch the next pass handles it.
func TestAOHPeerPurgeRecordWaitsForItsEpoch(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	next := peer.NewWorkspaceKey()
	next.Epoch = 2
	w.a.keys.keys = append(w.a.keys.keys, next)
	runPurge(t, w.a.d, "google", 1)
	w.tick(t, w.a)
	// A queued its tags under both epochs; the record names epoch 2.
	require.Contains(t, w.live(t), purge.RecordName(peer.AcctTag(next, keyX, 1), hostA))

	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer`), "left for a later keybox")
	assert.Equal(t, 1, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))

	w.b.keys.keys = append(w.b.keys.keys, next)
	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer`))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE origin = 'peer'`), "old tags under both epochs")
}

// A peer record that does not open is marked handled and changes nothing.
func TestAOHPeerPurgeRecordTamperedIsHandled(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.b.d)
	name := purge.RecordName(tagX(1), hostA)
	forged := peer.WorkspaceKey{ID: wsKey.ID, Epoch: wsKey.Epoch, Secret: [32]byte{9}} // not the workspace's secret
	rec, err := peer.SealRecord(forged, w.zone, name, []byte(`{"format":1,"id_tag":"00","id_epoch":1}`))
	require.NoError(t, err)
	out, err := w.f.Save(t.Context(), []transport.SaveItem{{Record: rec}})
	require.NoError(t, err)
	require.True(t, out[0].Saved)

	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, name))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
}

// Handled marks past the relay's retention are pruned; a queued tag is
// not, whatever its age, until its delete went through.
func TestAOHPurgeKeptRowsPruned(t *testing.T) {
	w := newWorld(t)
	old := time.Now().Add(-32 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	exec(t, w.a.d, `INSERT INTO handback_purge_peer (name, handled_at) VALUES ('purge/x/host-b', ?)`, old)
	exec(t, w.a.d, `INSERT INTO handback_purge_relay (tag, origin, record_saved, deleted, created_at) VALUES ('0123', 'peer', 1, 0, ?)`, old)
	require.NoError(t, w.a.p.Clean(t.Context(), w.view(t)))
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_peer`))
	assert.Equal(t, []string{"0123"}, tags(t, w.a.d), "its delete never went through")
}

// A's delete failed and the relay stayed away past the retention cut: the
// saved but undeleted row is not pruned, and once the relay answers the
// delete lands.
func TestAOHPurgeUndeletedRowOutlivesRetention(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.a)
	runPurge(t, w.a.d, "google", 1)
	w.f.FailNext("delete_by_tag", transport.ErrUnavailable)
	require.Error(t, w.a.p.Tick(t.Context(), w.f))
	require.Equal(t, 1, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE record_saved = 1 AND deleted = 0`))
	old := time.Now().Add(-40 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	exec(t, w.a.d, `UPDATE handback_purge_relay SET created_at = ?`, old)

	require.NoError(t, w.a.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, []string{tagX(1)}, tags(t, w.a.d), "an undeleted row is never pruned")
	require.Equal(t, 1, w.journalWithTag(t, tagX(1)))

	w.tick(t, w.a)
	assert.Zero(t, w.journalWithTag(t, tagX(1)), "the delete lands once the relay answers")
	assert.Zero(t, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`))
}

// refusing is the relay refusing every save of a record whose name holds
// tag; everything else goes to the fake.
type refusing struct {
	*memfake.Fake
	tag string
}

func (r refusing) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	out := make([]transport.Outcome, 0, len(items))
	for _, it := range items {
		if strings.Contains(it.Record.WireName(), r.tag) {
			out = append(out, transport.Outcome{Refused: transport.ErrRecordTooLarge})
			continue
		}
		o, err := r.Fake.Save(ctx, []transport.SaveItem{it})
		if err != nil {
			return nil, err
		}
		out = append(out, o...)
	}
	return out, nil
}

// The relay refuses the purge record of A's first queued purge for good:
// that row waits (logged once, its tag never in the log), and the next
// purge's record and delete still go through.
func TestAOHPurgeRefusedRowDoesNotBlockTheNext(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	w := newWorld(t)
	signIn(t, w.a.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	exec(t, w.a.d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
	w.ship(t, w.a)
	runPurge(t, w.a.d, "google", 1)
	runPurge(t, w.a.d, "slack", 1)
	require.NoError(t, w.a.p.RunOffline(t.Context()))
	require.Equal(t, 2, count(t, w.a.d, `SELECT COUNT(*) FROM handback_purge_relay`))
	var first, second string
	require.NoError(t, w.a.d.QueryRow(`SELECT tag FROM handback_purge_relay ORDER BY created_at, tag LIMIT 1`).Scan(&first))
	require.NoError(t, w.a.d.QueryRow(`SELECT tag FROM handback_purge_relay ORDER BY created_at, tag LIMIT 1 OFFSET 1`).Scan(&second))
	require.Equal(t, 1, w.journalWithTag(t, second))

	rt := refusing{Fake: w.f, tag: first}
	require.NoError(t, w.a.p.Tick(t.Context(), rt))
	require.NoError(t, w.a.p.Tick(t.Context(), rt))
	assert.Zero(t, w.journalWithTag(t, second), "the next purge's delete landed")
	assert.Contains(t, w.live(t), purge.RecordName(second, hostA))
	assert.Equal(t, 1, w.journalWithTag(t, first), "the refused one waits for its record")
	assert.Equal(t, []string{first}, tags(t, w.a.d))
	assert.Equal(t, 1, strings.Count(logs.String(), "waits for the relay"), "logged once per row: %s", logs.String())
	assert.NotContains(t, logs.String(), first)

	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	assert.Zero(t, w.journalWithTag(t, first), "a save that goes through lets it go")
	assert.Empty(t, tags(t, w.a.d))
}

// saveHostARecord saves A's purge record of X ending generation gen, as A's
// purger would, and returns its name.
func (w *world) saveHostARecord(t *testing.T, gen int) string {
	t.Helper()
	plain, err := json.Marshal(purge.Record{Format: purge.RecordFormat, IDTag: peer.AcctIDTag(wsKey, keyX), IDEpoch: wsKey.Epoch, Generation: gen})
	require.NoError(t, err)
	name := purge.RecordName(peer.AcctTag(wsKey, keyX, gen), hostA)
	rec, err := peer.SealRecord(wsKey, w.zone, name, plain)
	require.NoError(t, err)
	_, err = w.f.Save(t.Context(), []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectAbsent}}})
	require.NoError(t, err)
	return name
}

// A peer purge record of a huge generation (G) reaches B, whose account is
// still at generation L = 1: B queues its tags of its own generation L and
// of the last 64 generations up to G (under each ring epoch) and starts
// X's next records past G.
func TestAOHPeerPurgeRecordGenerationsCapped(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.b.d)
	next := peer.NewWorkspaceKey()
	next.Epoch = 2
	w.b.keys.keys = append(w.b.keys.keys, next)
	const huge = 1 << 30
	name := w.saveHostARecord(t, huge)

	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, (64+1)*2, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE origin = 'peer'`))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE tag = ?`, peer.AcctTag(wsKey, keyX, huge)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE tag = ?`, peer.AcctTag(next, keyX, huge-63)))
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE tag = ?`, peer.AcctTag(wsKey, keyX, huge-64)))
	for _, k := range []peer.WorkspaceKey{wsKey, next} {
		assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE tag = ?`, peer.AcctTag(k, keyX, 1)),
			"B's own generation L is always queued (epoch %d)", k.Epoch)
	}
	assert.Equal(t, huge+1, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, name))
}

// A record whose generation is past the ceiling (its G+1 could overflow)
// is malformed: handled, and nothing here changes.
func TestAOHPeerPurgeRecordGenerationPastCeilingIsHandled(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.b.d)
	name := w.saveHostARecord(t, purge.MaxRecordGeneration)

	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, name))
	assert.Zero(t, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay`))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
}

// scanFlaky is the relay whose change token gone is expired and whose
// first other cursor past 0 (the scan's second page) fails once,
// unavailable; every cursor asked is recorded.
type scanFlaky struct {
	*memfake.Fake
	gone   uint64
	failed bool
	asked  []uint64
}

func (f *scanFlaky) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	f.asked = append(f.asked, since)
	switch {
	case since == f.gone:
		return transport.Batch{}, transport.ErrTokenExpired
	case since != 0 && !f.failed:
		f.failed = true
		return transport.Batch{}, transport.ErrUnavailable
	}
	return f.Fake.Changes(ctx, zone, since)
}

// The expired-cursor scan meets a transient error on its second page: the
// first page's progress is kept, and the next pass goes on from the
// second page, not from cursor 0.
func TestAOHPeerPurgeRecordScanKeepsProgressOnError(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	fill(t, w, 2*memfake.PageLimit+100)
	runPurge(t, w.a.d, "google", 1)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	v := w.view(t)
	seq := v.Records[purgeRecord(1, hostA)]
	ft := &scanFlaky{Fake: w.f, gone: seq - 1}
	v.T = ft

	require.ErrorIs(t, w.b.p.Clean(t.Context(), v), transport.ErrUnavailable)
	require.Len(t, ft.asked, 3)
	assert.Equal(t, []uint64{seq - 1, 0}, ft.asked[:2])
	second := ft.asked[2]
	require.NotZero(t, second)
	ft.asked = nil
	require.NoError(t, w.b.p.Clean(t.Context(), v))
	require.NotEmpty(t, ft.asked)
	assert.Equal(t, second, ft.asked[0], "the next pass goes on from the second page")
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, purgeRecord(1, hostA)))
}

// fill saves n filler records into the zone.
func fill(t *testing.T, w *world, n int) {
	t.Helper()
	for i := 0; i < n; i += 100 {
		var items []transport.SaveItem
		for j := i; j < min(i+100, n); j++ {
			rec, err := peer.SealRecord(wsKey, w.zone, fmt.Sprintf("fill/%d", j), []byte("x"))
			require.NoError(t, err)
			items = append(items, transport.SaveItem{Record: rec})
		}
		_, err := w.f.Save(t.Context(), items)
		require.NoError(t, err)
	}
}

// A queued tag the relay does not take (ErrInvalidTag) waits on its own:
// the next row's delete still goes through.
func TestAOHPurgeInvalidTagDoesNotBlockTheNext(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	exec(t, w.a.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (1, 'm1', 's')`)
	w.ship(t, w.a)
	old := time.Now().Add(-time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	exec(t, w.a.d, `INSERT INTO handback_purge_relay (tag, origin, record_saved, deleted, created_at) VALUES ('a/b', 'peer', 1, 0, ?)`, old)
	runPurge(t, w.a.d, "google", 1)

	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	assert.Zero(t, w.journalWithTag(t, tagX(1)), "the next row's delete landed")
	assert.Equal(t, []string{"a/b"}, tags(t, w.a.d))
}

// expiring is the relay whose change token at is gone (the peer record's
// own cursor); every other cursor reads as the fake does.
type expiring struct {
	*memfake.Fake
	at uint64
}

func (e expiring) Changes(ctx context.Context, zone string, since uint64) (transport.Batch, error) {
	if since == e.at {
		return transport.Batch{}, transport.ErrTokenExpired
	}
	return e.Fake.Changes(ctx, zone, since)
}

// The peer's purge record sits past the page cap of one read from cursor
// 0 and its own cursor expired: each Clean goes on where the last one
// stopped, so B finds it within a bounded number of passes.
func TestAOHPeerPurgeRecordFoundPastThePageCap(t *testing.T) {
	defer purge.SetReadPages(2)()
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	// Five pages and a half before the record: off a page boundary, so no
	// page of the scan ends on the record's own (expired) cursor.
	const filler = 5*memfake.PageLimit + 100
	fill(t, w, filler)
	runPurge(t, w.a.d, "google", 1)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	v := w.view(t)
	seq := v.Records[purgeRecord(1, hostA)]
	require.Greater(t, seq, uint64(filler))
	v.T = expiring{Fake: w.f, at: seq - 1}

	handled := func() bool {
		return count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, purgeRecord(1, hostA)) == 1
	}
	require.NoError(t, w.b.p.Clean(t.Context(), v))
	require.False(t, handled(), "past one read's page cap")
	passes := 1
	for ; passes < 10 && !handled(); passes++ {
		require.NoError(t, w.b.p.Clean(t.Context(), v))
	}
	assert.True(t, handled(), "found within %d passes", passes)
	assert.Equal(t, 2, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
}

// Both hosts purged X at generation 1 and both signed X in again (gen 2)
// before either read the other's purge record: handling the old record
// leaves generation 2's data alone, on both hosts and on the relay.
func TestAOHPeerPurgeRecordOfAnOldGenerationKeepsNewData(t *testing.T) {
	w := newWorld(t)
	for _, n := range []*node{w.a, w.b} {
		signIn(t, n.d)
		runPurge(t, n.d, "google", 1)
		require.NoError(t, n.p.Tick(t.Context(), w.f))
	}
	require.Contains(t, w.live(t), purgeRecord(1, hostA))
	require.Contains(t, w.live(t), purgeRecord(1, hostB))
	for _, n := range []*node{w.a, w.b} {
		exec(t, n.d, `INSERT INTO google_accounts (id, email) VALUES (2, 'alice@example.com')`)
		require.NoError(t, accounts.Verify(t.Context(), n.d, "google", 2, "alice@example.com"))
		require.Equal(t, 2, count(t, n.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
		exec(t, n.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (2, ?, 's')`, "shipped-"+n.id)
		w.ship(t, n)
		exec(t, n.d, `INSERT INTO gmail_messages (account_id, id, subject) VALUES (2, ?, 's')`, "unshipped-"+n.id)
	}
	require.Equal(t, 2, w.journalWithTag(t, tagX(2)))

	w.tick(t, w.a)
	w.tick(t, w.b)
	w.tick(t, w.a)

	assert.Equal(t, 2, w.journalWithTag(t, tagX(2)), "generation 2's records stay on the relay")
	for _, n := range []*node{w.a, w.b} {
		other := hostB
		if n.id == hostB {
			other = hostA
		}
		assert.Equal(t, 1, count(t, n.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, purgeRecord(1, other)), n.id)
		assert.Equal(t, 2, count(t, n.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX), n.id)
		assert.Positive(t, count(t, n.d, `SELECT COUNT(*) FROM handback_log WHERE account_source = 'google'`), "%s: unshipped rows of gen 2 stay", n.id)
		assert.Zero(t, count(t, n.d, `SELECT COUNT(*) FROM handback_purge_relay`), n.id)
	}
}

// A purged X twice (generations 1 and 2) while B, still at generation 1,
// read neither record: B deletes its tags of both generations and starts
// X's next records past both, whichever record it handles first.
func TestAOHPeerPurgeRecordsCoverSkippedGenerations(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	runPurge(t, w.a.d, "google", 1)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	exec(t, w.a.d, `INSERT INTO google_accounts (id, email) VALUES (2, 'alice@example.com')`)
	require.NoError(t, accounts.Verify(t.Context(), w.a.d, "google", 2, "alice@example.com"))
	runPurge(t, w.a.d, "google", 2)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	require.Contains(t, w.live(t), purgeRecord(2, hostA))

	require.NoError(t, w.b.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, 3, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE origin = 'peer' AND tag = ?`, tagX(1)))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_relay WHERE origin = 'peer' AND tag = ?`, tagX(2)))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer`))
}

// The peer's purge record is past the relay's change-token window (its
// seq-1 cursor expired): B reads it from cursor 0 and handles it.
func TestAOHPeerPurgeRecordReadAfterCursorExpired(t *testing.T) {
	w := newWorld(t)
	signIn(t, w.a.d)
	signIn(t, w.b.d)
	exec(t, w.a.d, `INSERT INTO messages (channel_id, ts, user_id, text) VALUES ('1:C1', '1700000000.000100', '1:UA', 'hi')`)
	w.ship(t, w.a)
	runPurge(t, w.a.d, "google", 1)
	require.NoError(t, w.a.p.Tick(t.Context(), w.f))
	v := w.view(t)
	seq := v.Records[purgeRecord(1, hostA)]
	require.Greater(t, seq, uint64(1))
	w.f.ExpireBefore(w.zone, seq+1)

	require.NoError(t, w.b.p.Clean(t.Context(), v))
	assert.Equal(t, 1, count(t, w.b.d, `SELECT COUNT(*) FROM handback_purge_peer WHERE name = ?`, purgeRecord(1, hostA)))
	assert.Equal(t, 2, count(t, w.b.d, `SELECT generation FROM handback_account_map WHERE account_key = ?`, keyX))
}

// A row whose relay work is not done outlives the retention cut: a self
// row whose purge record was never saved (the only rotation request of
// its purge) and any row whose delete did not go through.
func TestAOHPurgeUnsavedRecordNotPruned(t *testing.T) {
	w := newWorld(t)
	old := time.Now().Add(-32 * 24 * time.Hour).UTC().Format("2006-01-02T15:04:05.000Z")
	exec(t, w.a.d, `INSERT INTO handback_purge_relay (tag, origin, id_tag, id_epoch, generation, record_saved, deleted, created_at)
		VALUES ('aa', 'self', 'ff', 1, 1, 0, 1, ?), ('bb', 'self', 'ff', 1, 1, 1, 0, ?), ('cc', 'peer', '', 0, 0, 1, 0, ?)`, old, old, old)
	require.NoError(t, w.a.p.Clean(t.Context(), w.view(t)))
	assert.Equal(t, []string{"aa", "bb", "cc"}, tags(t, w.a.d))
}

func tags(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT tag FROM handback_purge_relay ORDER BY tag`)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// simRing is the simulated world's one-key ring with its epoch list.
type simRing struct{ simtest.Ring }

func (r simRing) Epochs() []peer.EpochInfo { return []peer.EpochInfo{{Epoch: r.K.Epoch}} }

// The relay is down when X is purged: one runner tick still turns the
// pending purge into queued tags, so the plaintext key does not wait for
// the relay.
func TestAOHPurgeConvertsWhileRelayDown(t *testing.T) {
	w := simtest.New(t, hostA, hostB)
	var pg *purge.Purger
	n := w.Node(simtest.NodeConfig{ID: hostA, Peer: hostB, Primary: hostA, Role: journal.RolePrimary,
		Edit: func(c *host.Config) {
			pg = purge.New(purge.Config{DB: c.DB, Keys: simRing{simtest.Ring{K: w.Key}}, Zone: c.Zone, Self: c.Self})
			c.Offline = []host.OfflineStep{pg}
			c.Tickers = []host.Ticker{pg}
			c.Cleaners = []host.Cleaner{pg}
		}})
	signIn(t, n.DB)
	runPurge(t, n.DB, "google", 1)
	require.Equal(t, 1, count(t, n.DB, `SELECT COUNT(*) FROM handback_purge_pending`))

	n.View.SetDown(true)
	n.Tick()
	assert.Zero(t, count(t, n.DB, `SELECT COUNT(*) FROM handback_purge_pending`), "no plaintext key left")
	assert.Equal(t, 1, count(t, n.DB, `SELECT COUNT(*) FROM handback_purge_relay WHERE tag = ? AND record_saved = 0 AND deleted = 0`,
		peer.AcctTag(w.Key, keyX, 1)), "the relay work waits in the queue")
}
