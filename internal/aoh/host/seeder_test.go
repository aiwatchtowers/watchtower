package host_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/simtest"
)

// fakeSeeder records the runner's seed ticks and answers Ready and Yield
// as the test sets them.
type fakeSeeder struct {
	ticks    []host.SeedTick
	yield    bool
	notReady string
}

func (f *fakeSeeder) Tick(_ context.Context, s host.SeedTick) error {
	f.ticks = append(f.ticks, s)
	return nil
}

func (f *fakeSeeder) Ready() (bool, string)          { return f.notReady == "", f.notReady }
func (f *fakeSeeder) HoldShip() bool                 { return false }
func (f *fakeSeeder) Publish(*journal.AppliedRecord) {}
func (f *fakeSeeder) Yield() bool                    { return f.yield }

func (f *fakeSeeder) last() host.SeedTick { return f.ticks[len(f.ticks)-1] }

// TestAOHFencedShipIsNotDrained: a ship without the fence holds the
// fenced tables back, so its empty Pack is not reported as drained to the
// next tick's seeder, even once the lease is held again; a held ship that
// drained is.
func TestAOHFencedShipIsNotDrained(t *testing.T) {
	fs := &fakeSeeder{}
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Seeder = fs
		}
	})
	a.HubOff = true
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	b.Tick()
	require.True(t, held(b))
	a.HubOff = false

	// Fenced: a row of a fenced table waits, the ship packs nothing.
	write(t, b, "e0")
	_, err := a.DB.Exec(`INSERT INTO custom_emojis (name, url, updated_at) VALUES ('p1', 'https://example.com/p1.png', '2026-12-14T00:00:00Z')`)
	require.NoError(t, err)
	a.Tick()
	a.Tick()
	assert.True(t, fs.last().Fenced)
	assert.False(t, fs.last().Drained, "a fenced ship drained nothing")

	// The lease comes to the primary: the first held tick still reports
	// the fenced ship before it as not drained.
	b.HubOff = true
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	a.Tick()
	for i := 0; i < 6 && fs.last().Fenced; i++ {
		a.Tick()
	}
	require.False(t, fs.last().Fenced)
	assert.False(t, fs.last().Drained, "the ship before this tick ran fenced")
	a.Tick()
	a.Tick()
	assert.True(t, fs.last().Drained, "a held ship that packed everything")
}

// TestAOHLeaseLostMidShipIsNotDrained: the lease runs out during a ship
// that began held; the Pack after that holds back a fenced row written
// meanwhile and comes back empty, which is no drain.
func TestAOHLeaseLostMidShipIsNotDrained(t *testing.T) {
	fs := &fakeSeeder{}
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Seeder = fs
		}
	})
	a.Tick()
	b.Tick()
	a.Tick()
	require.True(t, held(a))
	b.HubOff = true
	a.Tick()
	require.True(t, fs.last().Drained, "a held ship with nothing left")

	require.True(t, a.Phase(simtest.Emoji(t, "first")))
	fired := false
	a.View.SetBeforeSave(func() {
		if fired {
			return
		}
		fired = true
		simtest.Emoji(t, "late")(a.DB)
		w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	})
	a.Tick()
	require.True(t, fired)
	a.View.SetBeforeSave(nil)
	a.Tick()
	assert.False(t, fs.last().Drained, "the last Pack of that ship ran fenced")
}

// TestAOHYieldOncePerPeerRecord: the asker hands the lease over for a
// peer's Wait once per peer record. A peer that answered and went quiet
// does not get the lease handed to it again on every re-take; a peer
// still awake (a newer record) does.
func TestAOHYieldOncePerPeerRecord(t *testing.T) {
	fs := &fakeSeeder{}
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Seeder = fs
		}
	})
	a.Tick()
	b.Tick()
	a.Tick()
	require.True(t, held(a))

	fs.yield, fs.notReady = true, host.ReasonReseeding
	b.HubOff = true
	a.Tick()
	a.Tick()
	require.Empty(t, w.Lease(t, primaryID).Holder, "handed back, nobody took it")

	// Past TTL the primary takes it again; the peer's record did not move.
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	for range 4 {
		a.Tick()
		w.Advance(lease.Renew)
	}
	assert.Equal(t, primaryID, w.Lease(t, primaryID).Holder, "no second hand-over to a quiet peer")

	// The peer is awake again: its new record gets the hand-over.
	b.HubOff = false
	b.Tick()
	a.Tick()
	a.Tick()
	b.Tick()
	b.Tick()
	assert.Equal(t, aohID, w.Lease(t, aohID).Holder, "the awake peer got the lease")
}

// TestAOHRequestHandbackWaitsForOwnReseed: the primary does not ask the
// lease back while its own seeder is not ready (its producer holds the
// lease to ship the seed).
func TestAOHRequestHandbackWaitsForOwnReseed(t *testing.T) {
	fs := &fakeSeeder{notReady: host.ReasonReseeding}
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Seeder = fs
		}
	})
	a.HubOff = true
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	b.Tick()
	require.True(t, held(b))
	a.HubOff = false
	for range 3 {
		a.Tick()
		b.Tick()
	}
	assert.True(t, held(b), "no hand-back asked while reseeding")
	assert.Contains(t, a.Host.Status().Reasons, host.ReasonReseeding)

	fs.notReady = ""
	for range 4 {
		a.Tick()
		b.Tick()
	}
	assert.Equal(t, primaryID, w.Lease(t, aohID).Holder, "asked once ready")
}
