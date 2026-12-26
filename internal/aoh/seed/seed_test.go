package seed_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/memory"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/seed"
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
	primaryID = "host-a"
	aohID     = "host-b"
)

// vault is a memory.Shipper stand-in: each ShipAll plans the next version;
// busy makes that many calls answer ErrVaultBusy first.
type vault struct {
	mu    sync.Mutex
	calls int
	ver   uint64
	busy  int
}

func (v *vault) ShipAll(context.Context, transport.Transport) (uint64, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	if v.busy > 0 {
		v.busy--
		return 0, memory.ErrVaultBusy
	}
	v.ver++
	return v.ver, nil
}

func (v *vault) n() int { v.mu.Lock(); defer v.mu.Unlock(); return v.calls }

type memAck struct{ v atomic.Uint64 }

func (m *memAck) MemApplied() uint64 { return m.v.Load() }

// rig is the primary host-a and the always-on host-b, each with a seeder
// built again on every Restart (a new process reads the stored state).
type rig struct {
	w        *simtest.World
	a, b     *simtest.Node
	vault    *vault
	mem      *memAck
	cfgOK    atomic.Bool
	ids      atomic.Int64
	seeders  map[string]*seed.Seeder
	seedersM sync.Mutex
}

type opts struct {
	vault       bool // the primary ships a vault copy, the AOH waits for it
	configFirst bool // the primary holds every ship until the config record
}

func newRig(t *testing.T, o opts) *rig {
	t.Helper()
	r := &rig{w: simtest.New(t, primaryID, aohID), vault: &vault{}, mem: &memAck{}, seeders: map[string]*seed.Seeder{}}
	r.cfgOK.Store(!o.configFirst)
	mk := func(id, other string, role journal.Role) *simtest.Node {
		return r.w.Node(simtest.NodeConfig{ID: id, Peer: other, Primary: primaryID, Role: role, Edit: func(c *host.Config) {
			sc := seed.Config{
				DB: c.DB, Role: role, Self: id, Peer: other, BaselineID: c.BaselineID,
				Now: r.w.Now,
				NewID: func() string {
					return fmt.Sprintf("req-%d", r.ids.Add(1))
				},
			}
			if role == journal.RolePrimary {
				sc.ConfigFirst = o.configFirst
				if o.vault {
					sc.Vault = r.vault
				}
			} else {
				sc.FirstSeed = true
				sc.ConfigApplied = func() (bool, error) { return r.cfgOK.Load(), nil }
				if o.vault {
					sc.Mem = r.mem
				}
			}
			s, err := seed.New(t.Context(), sc)
			require.NoError(t, err)
			c.Seeder = s
			r.seedersM.Lock()
			r.seeders[id] = s
			r.seedersM.Unlock()
		}})
	}
	r.a = mk(primaryID, aohID, journal.RolePrimary)
	r.b = mk(aohID, primaryID, journal.RoleAOH)
	return r
}

func (r *rig) ready(id string) (bool, string) {
	r.seedersM.Lock()
	defer r.seedersM.Unlock()
	return r.seeders[id].Ready()
}

// round ticks host-b, then host-a, n times.
func (r *rig) round(n int) {
	for range n {
		r.b.Tick()
		r.a.Tick()
	}
}

// untilSeeded ticks rounds until n's seeder is ready, at most max; no
// gated phase may start on n before.
func (r *rig) untilSeeded(t *testing.T, id string, maxRounds int) {
	t.Helper()
	n := r.a
	if id == aohID {
		n = r.b
	}
	for i := range maxRounds {
		if ok, _ := r.ready(id); ok {
			return
		}
		require.False(t, n.Phase(simtest.Emoji(t, "early")), "a gated phase before the seed (round %d)", i)
		r.round(1)
	}
	ok, why := r.ready(id)
	require.True(t, ok, "not seeded after %d rounds: %s", maxRounds, why)
}

func held(n *simtest.Node) bool { _, ok := n.Host.HeldNow(); return ok }

// unlogged runs a statement and drops the log rows it wrote: data a host
// held before the link.
func unlogged(t *testing.T, d *sql.DB, q string, args ...any) {
	t.Helper()
	_, err := d.Exec(q, args...)
	require.NoError(t, err)
	_, err = d.Exec(`DELETE FROM handback_log`)
	require.NoError(t, err)
}

func emoji(t *testing.T, d *sql.DB, name, url string) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO custom_emojis (name, url) VALUES (?, ?) ON CONFLICT(name) DO UPDATE SET url = excluded.url`, name, url)
	require.NoError(t, err)
}

func emojiURL(t *testing.T, d *sql.DB, name string) string {
	t.Helper()
	var u string
	require.NoError(t, d.QueryRow(`SELECT url FROM custom_emojis WHERE name = ?`, name).Scan(&u))
	return u
}

func count(t *testing.T, d *sql.DB, q string, args ...any) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(q, args...).Scan(&n))
	return n
}

// saveConfig puts a config record in the zone, as the primary's settings
// publisher does.
func (r *rig) saveConfig(t *testing.T) {
	t.Helper()
	rec, err := peer.SealRecord(r.w.Key, simtest.Zone, peer.ConfigName, []byte(`{}`))
	require.NoError(t, err)
	_, err = r.w.F.As(primaryID).Save(t.Context(), []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	require.NoError(t, err)
}

func seedStored(t *testing.T, d *sql.DB) bool {
	t.Helper()
	_, ok, err := journal.ReadSeed(t.Context(), d)
	require.NoError(t, err)
	return ok
}

// TestAOHSeedThenTakeoverNoRebackfill: the AOH's first seed carries the
// primary's rows and watermarks; until it is applied no gated phase runs
// there; after it, the AOH takes an expired lease, works from the
// primary's watermark (nothing to backfill) and ships nothing back of
// the seed. The primary drops its stored seed once the AOH applied it.
func TestAOHSeedThenTakeoverNoRebackfill(t *testing.T) {
	r := newRig(t, opts{})
	for _, d := range []*sql.DB{r.a.DB, r.b.DB} {
		unlogged(t, d, `INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
	}
	unlogged(t, r.a.DB, `UPDATE workspace SET inbox_last_processed_ts = 1765000000`)
	emoji(t, r.a.DB, "old", "https://example.com/old.png")
	unlogged(t, r.a.DB, `SELECT 1`)

	r.b.Tick()
	ok, why := r.ready(aohID)
	require.False(t, ok)
	assert.Equal(t, host.ReasonSeeding, why)
	assert.False(t, r.b.Phase(simtest.Emoji(t, "early")), "no gated phase before the seed")

	r.untilSeeded(t, aohID, 8)
	assert.Equal(t, []string{"old"}, simtest.Emojis(t, r.b.DB))
	assert.Equal(t, 1, count(t, r.b.DB, `SELECT COUNT(*) FROM workspace WHERE CAST(inbox_last_processed_ts AS INTEGER) = 1765000000`))
	r.round(2)
	assert.False(t, seedStored(t, r.a.DB), "the producer drops its seed once applied")
	assert.Zero(t, count(t, r.b.DB, `SELECT COUNT(*) FROM handback_batches`), "the seed's apply ships nothing back")

	// The primary goes away; the AOH takes the expired lease and works.
	r.a.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.b.Tick()
	r.b.Tick()
	require.True(t, held(r.b))
	require.True(t, r.b.Phase(simtest.Emoji(t, "new")))
	assert.Equal(t, 1, count(t, r.b.DB, `SELECT COUNT(*) FROM workspace WHERE CAST(inbox_last_processed_ts AS INTEGER) = 1765000000`), "the watermark is the primary's: no backfill")
}

// TestAOHSeedPublishesConfigFirst: with a settings publisher the primary
// ships nothing (no jr/ record, no seed) until its config record is in
// the zone; the AOH opens no gated phase until config, vault and snapshot
// all applied; a crash after config resumes with the vault copy.
func TestAOHSeedPublishesConfigFirst(t *testing.T) {
	r := newRig(t, opts{configFirst: true, vault: true})
	emoji(t, r.a.DB, "old", "https://example.com/old.png")
	r.round(3)
	for name := range r.w.Records(t, primaryID) {
		_, h, _, _, err := peer.ParseJournalName(name)
		assert.False(t, err == nil && h == primaryID, "no journal record before config: %s", name)
	}
	assert.False(t, seedStored(t, r.a.DB))
	assert.Zero(t, r.vault.n())

	r.saveConfig(t)
	r.vault.busy = 1 // a memory run holds the vault on the first try
	r.a.Tick()       // the view learns the config record
	r.a.Tick()
	require.Equal(t, 1, r.vault.n())
	assert.False(t, seedStored(t, r.a.DB), "no snapshot before the vault copy")
	r.a.Restart() // crash after config: the next process resumes with the vault
	r.a.Tick()
	r.a.Tick()
	assert.Equal(t, 2, r.vault.n())
	require.True(t, seedStored(t, r.a.DB))

	r.round(4)
	ok, why := r.ready(aohID)
	assert.False(t, ok, "config and vault not applied yet")
	assert.Equal(t, host.ReasonSeeding, why)
	assert.Equal(t, []string{"old"}, simtest.Emojis(t, r.b.DB), "the snapshot applied")
	r.cfgOK.Store(true)
	r.round(1)
	ok, _ = r.ready(aohID)
	assert.False(t, ok, "the vault copy not moved in yet")
	r.mem.v.Store(1)
	r.round(1)
	ok, _ = r.ready(aohID)
	assert.True(t, ok)
	assert.Equal(t, 2, r.vault.n(), "one full copy per request")
}

// TestAOHSeedGateWaitsForVaultManifest: a vault copy whose manifest has
// not moved in (MemApplied below the offer's version) keeps the gate shut
// with the snapshot fully applied; it opens on the ack.
func TestAOHSeedGateWaitsForVaultManifest(t *testing.T) {
	r := newRig(t, opts{vault: true})
	r.round(5)
	ok, _ := r.ready(aohID)
	require.False(t, ok)
	assert.False(t, r.b.Phase(simtest.Emoji(t, "x")))
	r.mem.v.Store(1)
	r.round(1)
	ok, _ = r.ready(aohID)
	assert.True(t, ok)
}

// TestAOHSeedShipsFullVault: a request plans exactly one full vault copy,
// whose version the offer carries; a restart of the producer mid-seed
// does not plan another.
func TestAOHSeedShipsFullVault(t *testing.T) {
	r := newRig(t, opts{vault: true})
	r.round(2) // the ask, then the primary reads it
	require.Equal(t, 1, r.vault.n())
	r.a.Restart()
	r.round(2)
	assert.Equal(t, 1, r.vault.n())
	rec := appliedOf(t, r, primaryID)
	require.NotNil(t, rec.Seed)
	assert.Equal(t, uint64(1), rec.Seed.Mem)
}

func appliedOf(t *testing.T, r *rig, of string) journal.AppliedRecord {
	t.Helper()
	plain := r.w.Records(t, aohID)[peer.AppliedPrefix+of]
	require.NotNil(t, plain)
	var rec journal.AppliedRecord
	require.NoError(t, json.Unmarshal(plain, &rec))
	return rec
}

// TestAOHSeedCrashDuringApplyResumes: the asker killed while the snapshot
// applies (part of it not shown yet) resumes from applied_seq in a new
// process; killed between the snapshot and the replay, the new process
// replays; the gate stays shut throughout.
func TestAOHSeedCrashDuringApplyResumes(t *testing.T) {
	r := newRig(t, opts{})
	for i := range 3 {
		emoji(t, r.a.DB, fmt.Sprintf("e%d", i), "https://example.com/e.png")
	}
	unlogged(t, r.a.DB, `SELECT 1`)
	r.b.Tick()
	r.a.Tick() // logs the seed, ships it
	r.b.View.SetHide(func(n string) bool { return simtest.JournalOf(n, primaryID, 2, 3) })
	r.round(2)
	r.cfgOK.Store(false)
	r.b.Restart()
	ok, why := r.ready(aohID)
	require.False(t, ok)
	assert.Equal(t, host.ReasonSeeding, why)
	r.b.View.SetHide(nil)
	r.round(2)
	ok, _ = r.ready(aohID)
	assert.False(t, ok, "the snapshot applied, the config not: no replay yet")
	assert.Len(t, simtest.Emojis(t, r.b.DB), 3)

	r.b.Restart() // crash between the snapshot and the replay
	r.cfgOK.Store(true)
	r.round(1)
	ok, _ = r.ready(aohID)
	assert.True(t, ok)
}

// TestAOHExpiredJournalReseedsBeforePhases: the primary back after the
// relay dropped a seq it never applied, which the AOH no longer stores
// either: its resend ask comes back gone, it asks a reseed, sets its own
// unshipped rows aside, takes the snapshot, replays them, and only then
// opens gated phases; its offline edit survives and ships.
func TestAOHExpiredJournalReseedsBeforePhases(t *testing.T) {
	r := newRig(t, opts{})
	r.untilSeeded(t, aohID, 8)

	// The primary goes away; the AOH holds and writes.
	r.a.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.b.Tick()
	r.b.Tick()
	require.True(t, held(r.b))
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e1", "https://example.com/e1.png") }))
	r.b.Tick()
	first := batches(t, r.b.DB)
	require.NotEmpty(t, first)
	require.True(t, r.b.Phase(func(d *sql.DB) {
		emoji(t, d, "e2", "https://example.com/e2.png")
		emoji(t, d, "x", "https://example.com/aoh.png")
	}))
	r.b.Tick()

	// The relay dropped the first seq; the AOH no longer has it.
	r.a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, first...) })
	_, err := r.b.DB.Exec(`DELETE FROM handback_batches WHERE seq <= ?`, first[len(first)-1])
	require.NoError(t, err)
	// Offline on the primary: its own edit of x, unshipped.
	emoji(t, r.a.DB, "x", "https://example.com/mac.png")

	r.a.HubOff = false
	asked := false
	for i := range 40 {
		r.a.Tick()
		st, err := journal.ReadAsker(t.Context(), r.a.DB)
		require.NoError(t, err)
		if st.Seeded == aohID {
			break
		}
		if st.ID != "" {
			asked = true
			ok, why := r.ready(primaryID)
			assert.False(t, ok)
			assert.Equal(t, host.ReasonReseeding, why)
		}
		assert.False(t, held(r.a), "no lease before the reseed (tick %d)", i)
		assert.False(t, r.a.Phase(simtest.Emoji(t, "early")), "no gated phase before the reseed (tick %d)", i)
		r.b.Tick()
		r.w.Advance(lease.Renew) // the holder renews; the gap's resend comes due
	}
	require.True(t, asked, "the gone seq opened a reseed")
	ok, _ := r.ready(primaryID)
	require.True(t, ok, "reseeded")
	assert.Equal(t, []string{"e1", "e2", "x"}, simtest.Emojis(t, r.a.DB))
	assert.Equal(t, "https://example.com/mac.png", emojiURL(t, r.a.DB, "x"), "the offline edit replayed over the snapshot")

	// The primary takes the lease back and its edit ships.
	r.round(4)
	require.True(t, held(r.a))
	r.round(2)
	assert.Equal(t, "https://example.com/mac.png", emojiURL(t, r.b.DB, "x"))
}

// TestAOHReseedFromFencedAOHHandsTheLeaseOver: the AOH shipped a seq the
// primary never got, then went quiet past the lease; the primary comes
// back and takes the lease, but the seq is gone from the relay and from
// the AOH. Its reseed's producer, the AOH, cannot ship without the lease
// and answers Wait; the primary hands the lease over, the AOH ships the
// seed, the primary replays and asks the lease back. No gated phase runs
// on the primary before the seed, and nothing waits forever.
func TestAOHReseedFromFencedAOHHandsTheLeaseOver(t *testing.T) {
	reseedFromFencedAOH(t, false)
}

// TestAOHReseedHandsTheLeaseOverWithRewindOwed: the same, with the AOH
// owing a sticky void's rewind (#3122) when the primary asks: its seeder
// still answers Wait, the primary hands the lease over, and the AOH
// rewinds and then seeds (a skipped seeder never said Wait, and neither
// host moved).
func TestAOHReseedHandsTheLeaseOverWithRewindOwed(t *testing.T) {
	reseedFromFencedAOH(t, true)
}

func reseedFromFencedAOH(t *testing.T, rewindOwed bool) {
	r := newRig(t, opts{})
	r.untilSeeded(t, aohID, 8)

	r.a.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.b.Tick()
	r.b.Tick()
	require.True(t, held(r.b))
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e1", "https://example.com/e1.png") }))
	r.b.Tick()
	first := batches(t, r.b.DB)
	require.NotEmpty(t, first)
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e2", "https://example.com/e2.png") }))
	r.b.Tick()
	r.a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, first...) })
	_, err := r.b.DB.Exec(`DELETE FROM handback_batches WHERE seq <= ?`, first[len(first)-1])
	require.NoError(t, err)

	// The AOH goes quiet past the lease; the primary takes it.
	r.b.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.a.HubOff = false
	r.a.Tick()
	r.a.Tick()
	require.False(t, held(r.a), "the takeover gate waits for the lost seq")
	if rewindOwed {
		_, err := r.b.DB.Exec(`INSERT INTO handback_watermarks (tbl, nkey, account_source, voided_at) VALUES ('workspace', '[]', '', 'c')`)
		require.NoError(t, err)
	}
	r.b.HubOff = false

	gaveUp := false
	for i := range 60 {
		if ok, _ := r.ready(primaryID); ok && held(r.a) {
			break
		}
		if ok, _ := r.ready(primaryID); !ok {
			assert.False(t, r.a.Phase(simtest.Emoji(t, "early")), "a gated phase before the seed (round %d)", i)
		}
		if held(r.b) {
			gaveUp = true
		}
		r.round(1)
		r.w.Advance(lease.Renew)
	}
	ok, why := r.ready(primaryID)
	require.True(t, ok, "reseeded: %s", why)
	require.True(t, held(r.a), "the lease came back")
	assert.True(t, gaveUp, "the AOH held the lease for the seed")
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, r.a.DB))
	if rewindOwed {
		var marks int
		require.NoError(t, r.b.DB.QueryRow(`SELECT COUNT(*) FROM handback_watermarks WHERE voided_at != ''`).Scan(&marks))
		assert.Zero(t, marks, "rewound while it held")
	}
}

// TestAOHHandBackOverExpiredTailAsksAndReseeds: the AOH hands the lease
// back naming its last seq, but every seq the primary has not applied is
// gone from the relay (and from the AOH) and nothing newer was shipped: no
// gap shows in the pull. The primary's gate asks for the tail on its own
// after ResendAfter; the answer is gone, a reseed runs, and the primary
// ends up holding with the AOH's rows.
func TestAOHHandBackOverExpiredTailAsksAndReseeds(t *testing.T) {
	r := newRig(t, opts{})
	r.untilSeeded(t, aohID, 8)

	r.a.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.b.Tick()
	r.b.Tick()
	require.True(t, held(r.b))
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e1", "https://example.com/e1.png") }))
	r.b.Tick()
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e2", "https://example.com/e2.png") }))
	r.b.Tick()
	all := batches(t, r.b.DB)
	require.NotEmpty(t, all)
	r.a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, all...) })
	_, err := r.b.DB.Exec(`DELETE FROM handback_batches`)
	require.NoError(t, err)

	r.a.HubOff = false
	for i := range 80 {
		if ok, _ := r.ready(primaryID); ok && held(r.a) {
			break
		}
		if ok, _ := r.ready(primaryID); !ok {
			assert.False(t, r.a.Phase(simtest.Emoji(t, "early")), "a gated phase before the seed (round %d)", i)
		}
		r.round(1)
		r.w.Advance(lease.Renew)
	}
	ok, why := r.ready(primaryID)
	require.True(t, ok, "reseeded: %s", why)
	require.True(t, held(r.a))
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, r.a.DB))
}

// TestAOHTailGoneBelowIncompleteSeqReseeds: as above, but the AOH's last
// seq is still stored and shows in the pull incomplete (a malformed
// record of it, the real one hidden), and every seq below it is gone. The
// primary stays catching up (no hand-back asked, no takeover gate), so the
// incomplete seq's own ask must start at applied+1: asked from its seq
// alone, the AOH would answer it and never say the seqs below are gone.
func TestAOHTailGoneBelowIncompleteSeqReseeds(t *testing.T) {
	r := newRig(t, opts{})
	r.untilSeeded(t, aohID, 8)

	r.a.HubOff = true
	r.w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	r.b.Tick()
	r.b.Tick()
	require.True(t, held(r.b))
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e1", "https://example.com/e1.png") }))
	r.b.Tick()
	require.True(t, r.b.Phase(func(d *sql.DB) { emoji(t, d, "e2", "https://example.com/e2.png") }))
	r.b.Tick()
	all := batches(t, r.b.DB)
	require.GreaterOrEqual(t, len(all), 2)
	last := all[len(all)-1]
	bogus := strings.Repeat("f", 32) // a valid tag no record of the seq carries
	r.a.View.SetHide(func(n string) bool {
		_, _, _, tag, err := peer.ParseJournalName(n)
		return simtest.JournalOf(n, aohID, all...) && (err != nil || tag != bogus)
	})
	rec, err := peer.SealRecord(r.w.Key, simtest.Zone, peer.JournalName(simtest.Link, aohID, last, bogus), []byte("not a batch"))
	require.NoError(t, err)
	_, err = r.w.F.As(aohID).Save(t.Context(), []transport.SaveItem{{Record: rec, Expect: transport.Expect{Mode: transport.ExpectNone}}})
	require.NoError(t, err)
	_, err = r.b.DB.Exec(`DELETE FROM handback_batches WHERE seq < ?`, last)
	require.NoError(t, err)

	r.a.HubOff = false
	for range 80 {
		if ok, _ := r.ready(primaryID); ok && held(r.a) {
			break
		}
		r.round(1)
		r.w.Advance(lease.Renew)
	}
	ok, why := r.ready(primaryID)
	require.True(t, ok, "reseeded: %s", why)
	require.True(t, held(r.a))
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, r.a.DB))
}

func batches(t *testing.T, d *sql.DB) []uint64 {
	t.Helper()
	rows, err := d.Query(`SELECT seq FROM handback_batches ORDER BY seq`)
	require.NoError(t, err)
	defer rows.Close()
	var out []uint64
	for rows.Next() {
		var s uint64
		require.NoError(t, rows.Scan(&s))
		out = append(out, s)
	}
	require.NoError(t, rows.Err())
	return out
}

// TestAOHSeedFromAOHWaitsForLease: the always-on host asked for a seed
// while its fence is not held logs nothing (Pack would void every row
// logged after the loss); it logs once it holds again.
func TestAOHSeedFromAOHWaitsForLease(t *testing.T) {
	d := db.OpenTestDB(t).DB
	_, err := journal.InstallTriggers(t.Context(), d, journal.RoleAOH)
	require.NoError(t, err)
	emoji(t, d, "e1", "https://example.com/e1.png")
	s, err := seed.New(t.Context(), seed.Config{DB: d, Role: journal.RoleAOH, Self: aohID, Peer: primaryID, BaselineID: simtest.Link})
	require.NoError(t, err)
	v := host.SeedTick{PeerApplied: &journal.AppliedRecord{Host: primaryID, SeedAsk: "req-1"}, Fenced: true}
	require.NoError(t, s.Tick(t.Context(), v))
	assert.False(t, seedStored(t, d))
	rec := journal.AppliedRecord{}
	s.Publish(&rec)
	require.NotNil(t, rec.Seed)
	assert.Equal(t, journal.SeedOffer{ID: "req-1", Wait: true}, *rec.Seed, "fenced: nothing logged, the offer asks for the lease")

	// Held again; this tick's Drained is of a ship before the seed was
	// logged, so End waits.
	v.Fenced, v.Drained = false, true
	require.NoError(t, s.Tick(t.Context(), v))
	assert.True(t, seedStored(t, d))
	s.Publish(&rec)
	require.NotNil(t, rec.Seed)
	assert.Equal(t, "req-1", rec.Seed.ID)
	assert.False(t, rec.Seed.Wait)
	assert.False(t, rec.Seed.Done, "the seed rows are not packed yet")

	// A later tick after a drained ship: what is still unpacked waits for
	// something Pack needs (a sign-in, an account key; here nothing ran
	// Pack at all, standing in for it), and End is set without it.
	require.NoError(t, s.Tick(t.Context(), v))
	s.Publish(&rec)
	assert.True(t, rec.Seed.Done, "End after a drained ship")
}

// TestAOHReseedAskerYieldsToWaitingProducer: the asker's producer
// answers Wait; the asker says Yield (the host hands the lease over), and
// skips nothing until something is logged.
func TestAOHReseedAskerYieldsToWaitingProducer(t *testing.T) {
	d := db.OpenTestDB(t).DB
	_, err := journal.InstallTriggers(t.Context(), d, journal.RolePrimary)
	require.NoError(t, err)
	s, err := seed.New(t.Context(), seed.Config{DB: d, Role: journal.RolePrimary, Self: primaryID, Peer: aohID, BaselineID: simtest.Link, NewID: func() string { return "req-9" }})
	require.NoError(t, err)
	require.NoError(t, s.Tick(t.Context(), host.SeedTick{Gone: true}))
	assert.False(t, s.Yield(), "no answer yet")
	st, err := journal.ReadAsker(t.Context(), d)
	require.NoError(t, err)
	require.Equal(t, "req-9", st.ID)

	wait := host.SeedTick{PeerApplied: &journal.AppliedRecord{Host: aohID, Seed: &journal.SeedOffer{ID: "req-9", Wait: true}}}
	require.NoError(t, s.Tick(t.Context(), wait))
	assert.True(t, s.Yield())
	st, err = journal.ReadAsker(t.Context(), d)
	require.NoError(t, err)
	assert.Equal(t, journal.PhaseAsked, st.Phase, "nothing logged: nothing skipped")

	// Another request's offer, or none: no yield.
	wait.PeerApplied.Seed.ID = "other"
	require.NoError(t, s.Tick(t.Context(), wait))
	assert.False(t, s.Yield())
}

// TestAOHSeedEndWaitsForLeaseAfterVoid (#3136): a fence void took the
// stored seed's rows, so none is left unpacked; End still waits for the
// lease, so the seed stays stored until the rewind under the regained
// lease has logged the voided keys again.
func TestAOHSeedEndWaitsForLeaseAfterVoid(t *testing.T) {
	d := db.OpenTestDB(t).DB
	_, err := journal.InstallTriggers(t.Context(), d, journal.RoleAOH)
	require.NoError(t, err)
	emoji(t, d, "e1", "https://example.com/e1.png")
	s, err := seed.New(t.Context(), seed.Config{DB: d, Role: journal.RoleAOH, Self: aohID, Peer: primaryID, BaselineID: simtest.Link})
	require.NoError(t, err)
	v := host.SeedTick{PeerApplied: &journal.AppliedRecord{Host: primaryID, SeedAsk: "req-1"}}
	require.NoError(t, s.Tick(t.Context(), v))
	require.True(t, seedStored(t, d))
	_, err = d.Exec(`DELETE FROM handback_log WHERE shipped_seq IS NULL`) // the void's take
	require.NoError(t, err)

	v.Fenced = true
	require.NoError(t, s.Tick(t.Context(), v))
	rec := journal.AppliedRecord{}
	s.Publish(&rec)
	require.NotNil(t, rec.Seed)
	assert.False(t, rec.Seed.Done, "no End while fenced")
	assert.True(t, rec.Seed.Wait)

	v.Fenced = false
	require.NoError(t, s.Tick(t.Context(), v))
	s.Publish(&rec)
	assert.True(t, rec.Seed.Done, "End once the lease is back")
}

// TestAOHSeedPrimaryEndWhileFenced: the primary never voids, so a seed with
// nothing left unpacked gets its End also while its fence is not held.
func TestAOHSeedPrimaryEndWhileFenced(t *testing.T) {
	d := db.OpenTestDB(t).DB
	_, err := journal.InstallTriggers(t.Context(), d, journal.RolePrimary)
	require.NoError(t, err)
	s, err := seed.New(t.Context(), seed.Config{DB: d, Role: journal.RolePrimary, Self: primaryID, Peer: aohID, BaselineID: simtest.Link})
	require.NoError(t, err)
	v := host.SeedTick{PeerApplied: &journal.AppliedRecord{Host: aohID, SeedAsk: "req-1"}}
	require.NoError(t, s.Tick(t.Context(), v))
	require.True(t, seedStored(t, d))
	_, err = d.Exec(`UPDATE handback_log SET shipped_seq = 1 WHERE shipped_seq IS NULL`) // packed
	require.NoError(t, err)
	v.Fenced = true
	require.NoError(t, s.Tick(t.Context(), v))
	rec := journal.AppliedRecord{}
	s.Publish(&rec)
	require.NotNil(t, rec.Seed)
	assert.True(t, rec.Seed.Done, "End with nothing unpacked")
}
