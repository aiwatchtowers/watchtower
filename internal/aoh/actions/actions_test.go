package actions_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/actions"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
)

func TestMain(m *testing.M) {
	if err := db.InitTestTemplate(); err != nil {
		fmt.Fprintf(os.Stderr, "testmain: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}

const (
	macID = "host-a" // the primary
	aohID = "host-b"
)

// pair is a world with the primary host-a and the always-on host-b, each
// runner carrying its owner actions runner (rebuilt on Restart, as a new
// process would).
func pair(t *testing.T) (*simtest.World, *simtest.Node, *simtest.Node) {
	t.Helper()
	w := simtest.New(t, macID, aohID)
	node := func(id, other string, role journal.Role) *simtest.Node {
		return w.Node(simtest.NodeConfig{ID: id, Peer: other, Primary: macID, Role: role, Edit: func(c *host.Config) {
			r := &actions.Runner{DB: c.DB, Self: c.Self, Zone: c.Zone, Keys: simtest.Ring{K: w.Key}, Now: w.Now}
			c.Tickers = append(c.Tickers, r)
			c.Appliers = append(c.Appliers, r)
			c.Cleaners = append(c.Cleaners, r)
		}})
	}
	return w, node(macID, aohID, journal.RolePrimary), node(aohID, macID, journal.RoleAOH)
}

func held(n *simtest.Node) bool { _, ok := n.Host.HeldNow(); return ok }

func submitIdea(t *testing.T, d *sql.DB, title string) int64 {
	t.Helper()
	tx, err := d.Begin()
	require.NoError(t, err)
	n, err := db.SubmitIdeaCreateTx(tx, "idea", title, "why "+title)
	require.NoError(t, err)
	require.NoError(t, tx.Commit())
	return n
}

func ideaTitles(t *testing.T, d *sql.DB) []string {
	t.Helper()
	rows, err := d.Query(`SELECT title FROM ideas ORDER BY id`)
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

func outbox(t *testing.T, d *sql.DB, n int64) *db.OwnerAction {
	t.Helper()
	a, err := db.GetOwnerAction(context.Background(), d, n)
	require.NoError(t, err)
	return a
}

func actRecords(t *testing.T, w *simtest.World) []string {
	t.Helper()
	var out []string
	for name := range w.Records(t, macID) {
		if strings.HasPrefix(name, peer.ActionPrefix) {
			out = append(out, name)
		}
	}
	return out
}

// TestAOHOwnerActionAppliedOnce: an idea created on the host without the
// lease reaches the holder once — even when its act record is sent again
// (a crash after the put, before saved) and the holder restarts in
// between — and the sender ends with the holder's idea and its id.
func TestAOHOwnerActionAppliedOnce(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	require.True(t, held(a))
	b.Tick()
	require.False(t, held(b))

	n := submitIdea(t, b.DB, "ship it")
	b.Tick() // sends act/host-b/<n>
	require.Equal(t, []string{actions.Name(aohID, n)}, actRecords(t, w))
	assert.True(t, outbox(t, b.DB, n).Saved)

	// A crash after the put and before saved=1: sent again.
	_, err := b.DB.Exec(`UPDATE handback_action_outbox SET saved = 0 WHERE n = ?`, n)
	require.NoError(t, err)
	b.Tick()
	a.Tick() // applies and ships
	a.Restart()
	_, err = b.DB.Exec(`UPDATE handback_action_outbox SET saved = 0 WHERE n = ?`, n)
	require.NoError(t, err)
	b.Tick() // sends it once more
	for range 3 {
		w.Advance(lease.Renew)
		a.Tick()
		b.Tick()
	}
	assert.Equal(t, []string{"ship it"}, ideaTitles(t, a.DB), "applied once on the holder")
	assert.Equal(t, []string{"ship it"}, ideaTitles(t, b.DB), "the holder's idea came back")
	var bID, aID int64
	require.NoError(t, a.DB.QueryRow(`SELECT id FROM ideas`).Scan(&bID))
	require.NoError(t, b.DB.QueryRow(`SELECT id FROM ideas`).Scan(&aID))
	assert.Equal(t, bID, aID)
	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	assert.True(t, got.Done)
	assert.Equal(t, bID, got.ResultID)
	assert.Empty(t, got.Refusal)
	assert.Empty(t, actRecords(t, w), "the act record is deleted once done")
	var applied string
	require.NoError(t, b.DB.QueryRow(`SELECT applied_by FROM owner_actions WHERE sender = ? AND n = ?`, aohID, n).Scan(&applied))
	assert.Equal(t, macID, applied)
}

// TestAOHOwnerActionSurvivesLeaseMove: an action the holder never applied
// is applied by the next holder — here its own sender, once host-a (the
// Mac) went away and its lease ran out — and only once.
func TestAOHOwnerActionSurvivesLeaseMove(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	require.True(t, held(a))
	b.Tick()
	n := submitIdea(t, b.DB, "moved")
	b.Tick() // sent; host-a goes away before it reads it
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	b.Tick()
	require.True(t, held(b), "host-b took the expired lease")
	b.Tick()
	assert.Equal(t, []string{"moved"}, ideaTitles(t, b.DB))
	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	assert.True(t, got.Done)

	a.Tick() // host-a is back
	for range 3 {
		w.Advance(lease.Renew)
		b.Tick()
		a.Tick()
	}
	assert.Equal(t, []string{"moved"}, ideaTitles(t, b.DB), "never applied twice")
	assert.Equal(t, []string{"moved"}, ideaTitles(t, a.DB))
	assert.Empty(t, actRecords(t, w))
}

// TestAOHChatBornIdeaGoesToHolder: a chat-born idea marked on the host
// without the lease is inserted by the holder without its chat mention
// (the chat never ships, P7); the sender adds the mention to the holder's
// idea once it is here.
func TestAOHChatBornIdeaGoesToHolder(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	b.Tick()
	id, n, err := (&db.DB{DB: b.DB}).SaveChatIdea("decision", "Use the relay\nbecause it is there", 7, 42, func() bool { return false })
	require.NoError(t, err)
	require.Zero(t, id, "no idea on a host without the lease")
	for range 3 {
		w.Advance(lease.Renew)
		b.Tick()
		a.Tick()
	}
	b.Tick()
	var chatBorn bool
	var title string
	require.NoError(t, a.DB.QueryRow(`SELECT chat_born, title FROM ideas`).Scan(&chatBorn, &title))
	assert.True(t, chatBorn)
	assert.Equal(t, "Use the relay", title)
	var onHolder int
	require.NoError(t, a.DB.QueryRow(`SELECT COUNT(*) FROM idea_mentions WHERE source = 'chat'`).Scan(&onHolder))
	assert.Zero(t, onHolder, "the chat mention stays on the sender")

	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	require.True(t, got.Done)
	var ideaID int64
	var ref string
	require.NoError(t, b.DB.QueryRow(`SELECT idea_id, ref FROM idea_mentions WHERE source = 'chat'`).Scan(&ideaID, &ref))
	assert.Equal(t, got.ResultID, ideaID)
	assert.Equal(t, "chat:7:42", ref)
}

// TestAOHOwnerActionRefused: a payload the holder will not apply is
// recorded refused, nothing inserted, and the sender sees the refusal.
func TestAOHOwnerActionRefused(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	b.Tick()
	res, err := b.DB.Exec(`INSERT INTO handback_action_outbox (kind, payload) VALUES ('idea.create', '{"kind":"nonsense","title":"x"}')`)
	require.NoError(t, err)
	n, err := res.LastInsertId()
	require.NoError(t, err)
	for range 3 {
		w.Advance(lease.Renew)
		b.Tick()
		a.Tick()
	}
	b.Tick()
	assert.Empty(t, ideaTitles(t, a.DB))
	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	assert.True(t, got.Done)
	assert.Zero(t, got.ResultID)
	assert.Contains(t, got.Refusal, "refused")
}

// TestAOHOwnerActionLeaseLostInsideWrite: held false inside the write
// transaction writes nothing; the action is applied by a later pass that
// holds.
func TestAOHOwnerActionLeaseLostInsideWrite(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	b.Tick()
	submitIdea(t, b.DB, "late")
	b.Tick()
	r := &actions.Runner{DB: a.DB, Self: macID, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Now: w.Now}
	calls := 0
	err := r.Apply(t.Context(), a.View, func() bool { calls++; return calls < 2 })
	require.NoError(t, err)
	assert.Equal(t, 2, calls, "asked before the action and inside its write")
	assert.Empty(t, ideaTitles(t, a.DB))
	var ledger int
	require.NoError(t, a.DB.QueryRow(`SELECT COUNT(*) FROM owner_actions`).Scan(&ledger))
	assert.Zero(t, ledger)

	a.Tick()
	assert.Equal(t, []string{"late"}, ideaTitles(t, a.DB))
}

// TestAOHOwnerActionHolderCrashAfterApply: the holder applies an action
// and dies before shipping it; the restarted holder ships the row it wrote
// (the journal log is in its database) and never applies the act again.
func TestAOHOwnerActionHolderCrashAfterApply(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	b.Tick()
	n := submitIdea(t, b.DB, "crash")
	b.Tick()
	r := &actions.Runner{DB: a.DB, Self: macID, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Now: w.Now}
	require.NoError(t, r.Apply(t.Context(), a.View, func() bool { return true }))
	require.Equal(t, []string{"crash"}, ideaTitles(t, a.DB))
	a.Restart()
	for range 3 {
		w.Advance(lease.Renew)
		a.Tick()
		b.Tick()
	}
	assert.Equal(t, []string{"crash"}, ideaTitles(t, a.DB))
	assert.Equal(t, []string{"crash"}, ideaTitles(t, b.DB))
	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	assert.True(t, got.Done)
}

// TestAOHOwnerActionAppliedThenLeaseMoves: the holder applies an action and
// ships it, then goes away; the sender takes the lease and never applies
// the action again (it reads the shipped ledger row first, or skips the act
// record by it).
func TestAOHOwnerActionAppliedThenLeaseMoves(t *testing.T) {
	w, a, b := pair(t)
	a.Tick()
	b.Tick()
	n := submitIdea(t, b.DB, "once")
	b.Tick() // sent
	a.Tick() // applied and shipped; host-a goes away now
	require.Equal(t, []string{"once"}, ideaTitles(t, a.DB))
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	for range 3 {
		b.Tick()
	}
	require.True(t, held(b), "host-b took the expired lease")
	assert.Equal(t, []string{"once"}, ideaTitles(t, b.DB), "never applied twice")
	var ledger int
	require.NoError(t, b.DB.QueryRow(`SELECT COUNT(*) FROM owner_actions WHERE sender = ? AND n = ?`, aohID, n).Scan(&ledger))
	assert.Equal(t, 1, ledger)
	got := outbox(t, b.DB, n)
	require.NotNil(t, got)
	assert.True(t, got.Done)
	assert.Empty(t, actRecords(t, w))
}

// TestAOHOwnerActionPutAgainBeforeRetention: an action the holder has not
// answered is put again a week after its last put, so a record the relay
// dropped (30-day retention) while the holder was away comes back; a fresh
// one is not put again.
func TestAOHOwnerActionPutAgainBeforeRetention(t *testing.T) {
	w, _, b := pair(t)
	ctx := t.Context()
	n := submitIdea(t, b.DB, "waiting")
	at := w.Now()
	r := &actions.Runner{DB: b.DB, Self: aohID, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Now: func() time.Time { return at }}
	require.NoError(t, r.Tick(ctx, b.View))
	require.Equal(t, []string{actions.Name(aohID, n)}, actRecords(t, w))

	z := &oauth.TransportZone{T: b.View, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Prefix: peer.ActionPrefix}
	require.NoError(t, z.Delete(ctx, actions.Name(aohID, n))) // the relay dropped it
	at = at.Add(24 * time.Hour)
	require.NoError(t, r.Tick(ctx, b.View))
	assert.Empty(t, actRecords(t, w), "a day after its put it is not sent again")

	at = at.Add(7 * 24 * time.Hour)
	require.NoError(t, r.Tick(ctx, b.View))
	assert.Equal(t, []string{actions.Name(aohID, n)}, actRecords(t, w), "a week after, it is put again")
}

// TestAOHOwnerActionSendSkipsFailingRow: a row whose put fails (here a
// payload too big for the relay, queued past the submit check) is reported
// and left for the next tick; the rows after it still go.
func TestAOHOwnerActionSendSkipsFailingRow(t *testing.T) {
	w, _, b := pair(t)
	big := fmt.Sprintf(`{"kind":"idea","title":%q}`, strings.Repeat("x", 4<<20))
	_, err := b.DB.Exec(`INSERT INTO handback_action_outbox (kind, payload) VALUES ('idea.create', ?)`, big)
	require.NoError(t, err)
	n := submitIdea(t, b.DB, "small")
	r := &actions.Runner{DB: b.DB, Self: aohID, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Now: w.Now}
	require.Error(t, r.Tick(t.Context(), b.View))
	assert.Equal(t, []string{actions.Name(aohID, n)}, actRecords(t, w))
	assert.True(t, outbox(t, b.DB, n).Saved)
}

// TestAOHOwnerActionTooBigRefusedAtSubmit: a payload over the cap is
// refused when it is queued, so it never blocks the outbox.
func TestAOHOwnerActionTooBigRefusedAtSubmit(t *testing.T) {
	_, _, b := pair(t)
	tx, err := b.DB.Begin()
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()
	_, err = db.SubmitIdeaCreateTx(tx, "idea", strings.Repeat("x", db.MaxOwnerActionPayload), "")
	require.ErrorIs(t, err, db.ErrOwnerActionRefused)
}

// TestAOHOwnerActionSendStopsWhenRelayDown: a relay that is down fails the
// first put; the tick stops there instead of trying every queued row.
func TestAOHOwnerActionSendStopsWhenRelayDown(t *testing.T) {
	w, _, b := pair(t)
	submitIdea(t, b.DB, "one")
	submitIdea(t, b.DB, "two")
	b.View.SetDown(true)
	calls := 0
	var counting transport.Transport = countingSaves{Transport: b.View, n: &calls}
	r := &actions.Runner{DB: b.DB, Self: aohID, Zone: simtest.Zone, Keys: simtest.Ring{K: w.Key}, Now: w.Now}
	err := r.Tick(t.Context(), counting)
	require.Error(t, err)
	assert.NotErrorIs(t, err, oauth.ErrRecordRefused)
	assert.Equal(t, 1, calls, "stopped at the first transport failure")
}

type countingSaves struct {
	transport.Transport
	n *int
}

func (c countingSaves) Save(ctx context.Context, items []transport.SaveItem) ([]transport.Outcome, error) {
	*c.n++
	return c.Transport.Save(ctx, items)
}

// TestAOHOwnerActionPrunedByDoneAt: a row is pruned a month after it was
// done, however long it waited before; an answer of a minute ago stays.
func TestAOHOwnerActionPrunedByDoneAt(t *testing.T) {
	_, _, b := pair(t)
	ctx := t.Context()
	old := submitIdea(t, b.DB, "old")
	fresh := submitIdea(t, b.DB, "fresh")
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	// Both queued two months ago; old answered 31 days ago, fresh a minute ago.
	_, err := b.DB.Exec(`UPDATE handback_action_outbox SET created_at = ?`, now.AddDate(0, -2, 0).Format("2006-01-02T15:04:05.000Z"))
	require.NoError(t, err)
	for n, at := range map[int64]time.Time{old: now.AddDate(0, 0, -31), fresh: now.Add(-time.Minute)} {
		row := *outbox(t, b.DB, n) // read before Begin: the pool holds one connection
		tx, err := b.DB.Begin()
		require.NoError(t, err)
		_, err = db.FinishOwnerActionTx(ctx, tx, row, db.OwnerActionApplied{ResultID: 9}, at)
		require.NoError(t, err)
		require.NoError(t, tx.Commit())
	}
	require.NoError(t, db.PruneOwnerActions(ctx, b.DB, now.Add(-30*24*time.Hour)))
	assert.Nil(t, outbox(t, b.DB, old))
	require.NotNil(t, outbox(t, b.DB, fresh))
	assert.True(t, outbox(t, b.DB, fresh).Done)
}
