package host_test

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/simtest"
)

// The sticky watermark void, runner side (#3122, AOH-04, ask #2682): the
// runner holding the lease again rewinds every voided watermark before its
// gate opens, and only once no phase of the lost hold is still open.
// Writers of the watermark: the gated phases (shut until the rewind), the
// rewind (the runner's goroutine) and the apply of the peer's rows (only
// raises, to a value the peer has).

func inboxWatermark(v float64) func(d *sql.DB) {
	return func(d *sql.DB) {
		if _, err := d.Exec(`UPDATE workspace SET inbox_last_processed_ts = ?`, v); err != nil {
			panic(err)
		}
	}
}

func inboxTS(t *testing.T, d *sql.DB) float64 {
	t.Helper()
	var v float64
	require.NoError(t, d.QueryRow(`SELECT inbox_last_processed_ts FROM workspace`).Scan(&v))
	return v
}

// watermarkPair: both hosts have the workspace row; host-b, holding the
// lease, shipped the Inbox watermark 100.5 and host-a applied it; then
// host-b lost the lease with a phase open.
func watermarkPair(t *testing.T, opts ...func(string, *host.Config)) (*simtest.World, *simtest.Node, *simtest.Node) {
	t.Helper()
	var opt func(string, *host.Config)
	if len(opts) > 0 {
		opt = opts[0]
	}
	w, a, b := pair(t, opt)
	for _, n := range []*simtest.Node{a, b} {
		_, err := n.DB.Exec(`INSERT INTO workspace (id, name) VALUES ('T1', 'acme')`)
		require.NoError(t, err)
	}
	b.Tick()
	require.True(t, b.Phase(inboxWatermark(100.5)))
	b.Tick()
	a.Tick()
	require.InDelta(t, 100.5, inboxTS(t, a.DB), 0)

	require.True(t, b.Host.PhaseStart("long"))
	b.View.SetDown(true)
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	require.False(t, held(b))
	inboxWatermark(4242.5)(b.DB) // the phase of the lost hold goes on
	return w, a, b
}

// TestAOHRegainedLeaseRewindsVoidedWatermark: the regained lease voids the
// watermark written after the loss and rewinds it to the shipped 100.5
// before any phase starts; a later change of the row ships nothing past
// the void, and the holder's own processing ships from there.
func TestAOHRegainedLeaseRewindsVoidedWatermark(t *testing.T) {
	_, a, b := watermarkPair(t)
	b.Host.PhaseEnd()
	b.View.SetDown(false)
	b.Tick()
	require.True(t, held(b))
	assert.InDelta(t, 100.5, inboxTS(t, b.DB), 0, "rewound before the gate opened")

	require.True(t, b.Phase(func(d *sql.DB) {
		_, err := d.Exec(`UPDATE workspace SET compose_last_run_ts = 77.5`)
		require.NoError(t, err)
	}))
	b.Tick()
	a.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, a.DB), 0, "nothing past the void reaches the peer")

	require.True(t, b.Phase(inboxWatermark(4343.5)))
	b.Tick()
	a.Tick()
	assert.InDelta(t, 4343.5, inboxTS(t, a.DB), 0, "the holder's own processing ships")
}

// TestAOHRewindWaitsForLostHoldPhase: a phase of the lost hold still open
// when the lease comes back keeps the rewind and the gate waiting; it
// could still advance the watermark. Once it ends, the next tick rewinds
// what it wrote.
func TestAOHRewindWaitsForLostHoldPhase(t *testing.T) {
	_, a, b := watermarkPair(t)
	b.View.SetDown(false)
	b.Tick()
	b.Tick()
	assert.InDelta(t, 4242.5, inboxTS(t, b.DB), 0, "not rewound under the open phase")
	inboxWatermark(4250.5)(b.DB)
	b.Host.PhaseEnd()
	assert.False(t, b.Host.PhaseStart("x"), "the gate stays shut until the rewind")

	b.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, b.DB), 0)
	require.True(t, b.Phase(func(*sql.DB) {}), "open after the rewind")
	b.Tick()
	a.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, a.DB), 0)
}

// TestAOHRewindOwedAcrossRestart: a crash after the void, before the
// rewind (the restart finds the key still void, at the same epoch: no void
// pass is owed): the restarted runner keeps its gate shut and rewinds at
// its first held tick.
func TestAOHRewindOwedAcrossRestart(t *testing.T) {
	_, a, b := watermarkPair(t)
	b.Host.PhaseEnd()
	b.View.SetDown(false)
	b.Tick() // the void pass marks the key; then the "crash" puts it back
	_, err := b.DB.Exec(`UPDATE handback_watermarks SET voided_at = 'x'`)
	require.NoError(t, err)
	inboxWatermark(4242.5)(b.DB)
	b.Restart()
	assert.False(t, b.Host.PhaseStart("x"), "shut before the first tick")
	b.Tick()
	require.True(t, held(b))
	assert.InDelta(t, 100.5, inboxTS(t, b.DB), 0)
	require.True(t, b.Phase(func(*sql.DB) {}))
	b.Tick()
	a.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, a.DB), 0)
}

// TestAOHVoidPassWaitsForLostHoldPhase: the void pass itself waits for a
// phase of the lost hold (codex review of #3122): a row that phase writes
// after the lease is back, but before it ends, is past the cut-off too and
// never ships under the new epoch as if processed under it.
func TestAOHVoidPassWaitsForLostHoldPhase(t *testing.T) {
	_, a, b := watermarkPair(t)
	b.View.SetDown(false)
	b.Tick()
	simtest.Emoji(t, "late")(b.DB)
	b.Host.PhaseEnd()
	b.Tick()
	b.Tick()
	a.Tick()
	assert.NotContains(t, simtest.Emojis(t, a.DB), "late", "a row of the lost hold's phase shipped under the new epoch")
	assert.InDelta(t, 100.5, inboxTS(t, a.DB), 0)

	require.True(t, b.Phase(simtest.Emoji(t, "own")))
	b.Tick()
	a.Tick()
	assert.Contains(t, simtest.Emojis(t, a.DB), "own", "the holder's own writes ship")
}

// TestAOHSeedWaitsForRewind: the seeder is never skipped while a rewind
// waits for the lost hold's phase (codex review of #3122): it runs as
// fenced (here through the void pass still owed), so a new seed waits and
// says so (Wait) and the lease talk goes on. Once the rewind is done the
// seeder runs held again. A rewind owed after the void pass is
// TestAOHSeedFencedWhileRewindOwed's.
func TestAOHSeedWaitsForRewind(t *testing.T) {
	fs := &fakeSeeder{}
	_, _, b := watermarkPair(t, func(id string, c *host.Config) {
		if id == aohID {
			c.Seeder = fs
		}
	})
	b.View.SetDown(false)
	b.Tick() // the lease is back; the lost hold's phase keeps the void pass and the rewind waiting
	var marks int
	require.NoError(t, b.DB.QueryRow(`SELECT COUNT(*) FROM handback_watermarks WHERE voided_at != ''`).Scan(&marks))
	require.Equal(t, 1, marks)
	before := len(fs.ticks)
	b.Tick()
	require.Greater(t, len(fs.ticks), before, "the seeder still runs: the lease talk goes on")
	assert.True(t, fs.last().Fenced, "a rewind is owed: the seeder runs as fenced")

	b.Host.PhaseEnd()
	b.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, b.DB), 0)
	assert.False(t, fs.last().Fenced, "held and rewound: the seeder runs held")
}

// TestAOHSeedFencedWhileRewindOwed: a rewind that fails at a held tick
// with no void pass owed (a write error; here a trigger refuses it) keeps
// the seeder fenced until a rewind succeeds: held, it would log a seed
// carrying the voided watermark.
func TestAOHSeedFencedWhileRewindOwed(t *testing.T) {
	fs := &fakeSeeder{}
	w, _, b := watermarkPair(t, func(id string, c *host.Config) {
		if id == aohID {
			c.Seeder = fs
		}
	})
	b.Host.PhaseEnd()
	mustRun(t, b.DB, `CREATE TRIGGER test_no_rewind BEFORE UPDATE OF voided_at ON handback_watermarks WHEN NEW.voided_at = '' BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	b.View.SetDown(false)
	b.Tick()
	b.Tick()
	require.Equal(t, aohID, w.Lease(t, aohID).Holder, "the lease is back")
	require.InDelta(t, 4242.5, inboxTS(t, b.DB), 0, "the rewind failed")
	var marks int
	require.NoError(t, b.DB.QueryRow(`SELECT COUNT(*) FROM handback_watermarks WHERE voided_at != ''`).Scan(&marks))
	require.Equal(t, 1, marks, "the mark stays: the rewind is owed")
	assert.True(t, fs.last().Fenced, "a rewind is owed: the seeder runs as fenced")

	mustRun(t, b.DB, `DROP TRIGGER test_no_rewind`)
	b.Tick()
	assert.InDelta(t, 100.5, inboxTS(t, b.DB), 0)
	assert.False(t, fs.last().Fenced)
}
