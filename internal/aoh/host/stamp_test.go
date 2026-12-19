package host_test

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/purge"
)

// dbGrants is the runner's grant list over a node's database, as
// cmd/aoh_runner.go wires it.
type dbGrants struct{ d *sql.DB }

func (g dbGrants) Grants(ctx context.Context) ([]journal.HostAccount, []journal.HostConnection, error) {
	return oauth.HostGrants(ctx, g.d)
}

const stampKey = "google:a@example.com"

// stampPair is a pair whose runners publish their grants; host-b (the
// AOH) takes the free lease and is the holder.
func stampPair(t *testing.T) (*simtest.World, *simtest.Node, *simtest.Node) {
	t.Helper()
	w, a, b := pair(t, func(_ string, c *host.Config) {
		c.Grants = dbGrants{c.DB}
		c.TickEvery = time.Hour // under Run: only the first tick and kicks
	})
	b.Tick()
	require.True(t, held(b), "host-b holds the lease")
	return w, a, b
}

// seedAccount adds the google account a@example.com as id 1, mapped to
// stampKey when mapped, with access_ok_at access.
func seedAccount(t *testing.T, d *sql.DB, access string, mapped bool) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO google_accounts (id, email, label, client_id, access_ok_at) VALUES (1, 'a@example.com', '', '', ?)`, access)
	require.NoError(t, err)
	if mapped {
		mapAccount(t, d)
	}
}

func mapAccount(t *testing.T, d *sql.DB) {
	t.Helper()
	_, err := d.Exec(`INSERT INTO handback_account_map (account_key, account_source, account_id, verified_at) VALUES (?, 'google', 1, 'x')`, stampKey)
	require.NoError(t, err)
}

func accessOK(t *testing.T, d *sql.DB) string {
	t.Helper()
	var s string
	require.NoError(t, d.QueryRow(`SELECT access_ok_at FROM google_accounts WHERE id = 1`).Scan(&s))
	return s
}

func rfc(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func fullRules(db.PurgeAccount) purge.Rule { return purge.RuleFull }

func openPurges(t *testing.T, d *sql.DB, reason string) int {
	t.Helper()
	var n int
	require.NoError(t, d.QueryRow(`SELECT COUNT(*) FROM account_purges WHERE reason = ? AND state IN ('scheduled','running')`, reason).Scan(&n))
	return n
}

// TestAOHAccessStampAdvancesLease: a host without the lease whose own
// access_ok_at is 31 days old takes the holder's fresh stamp, so the lease
// pass after it schedules no lease purge and cancels one scheduled before
// (P12 (a), PURGE-01 amendment).
func TestAOHAccessStampAdvancesLease(t *testing.T) {
	w, a, b := stampPair(t)
	fresh := rfc(time.Now().Add(-time.Hour))
	seedAccount(t, b.DB, fresh, true)
	seedAccount(t, a.DB, rfc(time.Now().Add(-31*24*time.Hour)), true)

	// Control: on its own clock host-a's lease pass schedules the purge.
	_, err := purge.Apply(&db.DB{DB: a.DB}, fullRules, true, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, openPurges(t, a.DB, purge.ReasonLease), "a 31-day-old clock schedules the lease purge")

	b.Tick() // publishes its stamp
	t0 := w.Now()
	w.Advance(time.Second)
	a.Tick()
	assert.Equal(t, fresh, accessOK(t, a.DB), "the holder's stamp moved host-a's clock")
	assert.True(t, a.Host.StampsSince(t0), "the holder's stamps are applied this cycle")

	acts, err := purge.Apply(&db.DB{DB: a.DB}, fullRules, true, time.Now())
	require.NoError(t, err)
	assert.Len(t, acts.Cancel, 1, "the scheduled lease row is cancelled")
	assert.Empty(t, acts.Schedule)
	assert.Equal(t, 0, openPurges(t, a.DB, purge.ReasonLease))
}

// TestAOHAccessStampNeverClearsRevocation: an account revoked on this host
// takes no stamp, so the peer's access never cancels this host's revoke
// purge (grants are per host).
func TestAOHAccessStampNeverClearsRevocation(t *testing.T) {
	_, a, b := stampPair(t)
	seedAccount(t, b.DB, rfc(time.Now().Add(-time.Hour)), true)
	old := rfc(time.Now().Add(-48 * time.Hour))
	seedAccount(t, a.DB, old, true)
	_, err := a.DB.Exec(`UPDATE google_accounts SET status = 'revoked', revoked_at = ? WHERE id = 1`, rfc(time.Now().Add(-24*time.Hour)))
	require.NoError(t, err)
	_, err = purge.Apply(&db.DB{DB: a.DB}, fullRules, true, time.Now())
	require.NoError(t, err)
	require.Equal(t, 1, openPurges(t, a.DB, purge.ReasonRevoked))

	b.Tick()
	a.Tick()
	assert.Equal(t, old, accessOK(t, a.DB), "a revoked account takes no stamp")
	acts, err := purge.Apply(&db.DB{DB: a.DB}, fullRules, true, time.Now())
	require.NoError(t, err)
	assert.Empty(t, acts.Cancel)
	assert.Equal(t, 1, openPurges(t, a.DB, purge.ReasonRevoked), "the revoke purge stays due")
}

// TestAOHPurgeLeaseSkippedWhenRelayUnreachable: with the relay out of
// reach the runner reads no applied record and applies nothing, so it
// never says the stamps are in (the daemon then skips the lease pass,
// TestAOHPurgeLeaseSkippedWhileJournalBehind); once the relay is back the
// next tick applies them.
func TestAOHPurgeLeaseSkippedWhenRelayUnreachable(t *testing.T) {
	w, a, b := stampPair(t)
	fresh := rfc(time.Now().Add(-time.Hour))
	seedAccount(t, b.DB, fresh, true)
	stale := rfc(time.Now().Add(-31 * 24 * time.Hour))
	seedAccount(t, a.DB, stale, true)
	b.Tick()

	t0 := w.Now()
	w.Advance(time.Second)
	a.View.SetDown(true)
	a.Tick()
	assert.False(t, a.Host.StampsSince(t0), "no stamps while the relay is down")
	assert.Equal(t, stale, accessOK(t, a.DB))

	a.View.SetDown(false)
	a.Tick()
	assert.True(t, a.Host.StampsSince(t0))
	assert.Equal(t, fresh, accessOK(t, a.DB))
}

// TestAOHAccessStampRules: the unit cases of the stamp apply.
func TestAOHAccessStampRules(t *testing.T) {
	t.Run("never backward", func(t *testing.T) {
		_, a, b := stampPair(t)
		seedAccount(t, b.DB, rfc(time.Now().Add(-48*time.Hour)), true)
		newer := rfc(time.Now().Add(-time.Hour))
		seedAccount(t, a.DB, newer, true)
		b.Tick()
		a.Tick()
		assert.Equal(t, newer, accessOK(t, a.DB))
	})

	t.Run("capped at now", func(t *testing.T) {
		_, a, b := stampPair(t)
		seedAccount(t, b.DB, rfc(time.Now().Add(48*time.Hour)), true)
		seedAccount(t, a.DB, rfc(time.Now().Add(-48*time.Hour)), true)
		b.Tick()
		a.Tick()
		got, err := time.Parse(time.RFC3339, accessOK(t, a.DB))
		require.NoError(t, err)
		assert.False(t, got.After(time.Now().Add(time.Second)), "capped at this host's now, got %s", got)
		assert.True(t, got.After(time.Now().Add(-time.Minute)))
	})

	t.Run("unmapped key waits", func(t *testing.T) {
		w, a, b := stampPair(t)
		fresh := rfc(time.Now().Add(-time.Hour))
		seedAccount(t, b.DB, fresh, true)
		stale := rfc(time.Now().Add(-31 * 24 * time.Hour))
		seedAccount(t, a.DB, stale, false)
		b.Tick()
		t0 := w.Now()
		w.Advance(time.Second)
		a.Tick()
		assert.Equal(t, stale, accessOK(t, a.DB), "no mapping, no stamp")
		assert.True(t, a.Host.StampsSince(t0), "an unmapped account does not hold the others back")

		mapAccount(t, a.DB)
		a.Tick()
		assert.Equal(t, fresh, accessOK(t, a.DB), "applied once mapped")
	})

	t.Run("holder takes no stamp and is not asked", func(t *testing.T) {
		w, a, b := stampPair(t)
		stale := rfc(time.Now().Add(-31 * 24 * time.Hour))
		seedAccount(t, b.DB, stale, true)
		seedAccount(t, a.DB, rfc(time.Now().Add(-time.Hour)), true)
		a.Tick() // the non-holder publishes its newer clock
		t0 := w.Now()
		w.Advance(time.Second)
		b.Tick()
		assert.Equal(t, stale, accessOK(t, b.DB), "the holder counts only its own syncs")
		assert.False(t, b.Host.StampsSince(t0), "the holder applies no stamps")
	})

	t.Run("not before the cycle", func(t *testing.T) {
		w, a, b := stampPair(t)
		b.Tick()
		a.Tick()
		w.Advance(time.Second)
		assert.False(t, a.Host.StampsSince(w.Now()), "stamps applied before syncStart do not count")
	})

	t.Run("a fresh runner has none", func(t *testing.T) {
		w, a, b := stampPair(t)
		b.Tick()
		a.Tick()
		a.Restart()
		assert.False(t, a.Host.StampsSince(w.Now().Add(-time.Hour)), "not kept across a restart")
	})
}

// runNode runs n's runner loop until the test ends, and waits for it.
func runNode(t *testing.T, n *simtest.Node) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = n.Host.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// TestAOHRefreshStamps: the daemon's on-demand refresh runs one tick of
// the runner loop after the call and reports its stamp outcome: applied,
// stampsAt set; the relay down, an error and stampsAt left unset; no loop
// running, an error within the budget.
func TestAOHRefreshStamps(t *testing.T) {
	t.Run("success sets stampsAt", func(t *testing.T) {
		w, a, b := stampPair(t)
		fresh := rfc(time.Now().Add(-time.Hour))
		seedAccount(t, b.DB, fresh, true)
		seedAccount(t, a.DB, rfc(time.Now().Add(-31*24*time.Hour)), true)
		b.Tick()
		t0 := w.Now()
		w.Advance(time.Second)
		runNode(t, a)
		require.NoError(t, a.Host.RefreshStamps(t.Context()))
		assert.True(t, a.Host.StampsSince(t0))
		assert.Equal(t, fresh, accessOK(t, a.DB))
	})

	t.Run("a failed read leaves it unset", func(t *testing.T) {
		w, a, b := stampPair(t)
		seedAccount(t, b.DB, rfc(time.Now().Add(-time.Hour)), true)
		stale := rfc(time.Now().Add(-31 * 24 * time.Hour))
		seedAccount(t, a.DB, stale, true)
		b.Tick()
		a.View.SetDown(true)
		runNode(t, a)
		assert.Error(t, a.Host.RefreshStamps(t.Context()))
		assert.False(t, a.Host.StampsSince(w.Now().Add(-time.Hour)))
		assert.Equal(t, stale, accessOK(t, a.DB))
	})

	t.Run("the holder is not the stamp writer", func(t *testing.T) {
		_, _, b := stampPair(t)
		runNode(t, b)
		assert.Error(t, b.Host.RefreshStamps(t.Context()))
	})

	t.Run("no runner loop: the budget ends it", func(t *testing.T) {
		_, a, _ := stampPair(t)
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		assert.ErrorIs(t, a.Host.RefreshStamps(ctx), context.DeadlineExceeded)
	})
}

// TestAOHAccessStampOldHolderBuild: a holder on a build that publishes its
// account lists without access stamps (Grants, no Stamps) gives no
// stamps: the record is not taken as "every clock applied", so stampsAt
// stays unset and the refresh fails.
func TestAOHAccessStampOldHolderBuild(t *testing.T) {
	w, a, b := stampPair(t)
	seedAccount(t, b.DB, rfc(time.Now().Add(-time.Hour)), true)
	stale := rfc(time.Now().Add(-31 * 24 * time.Hour))
	seedAccount(t, a.DB, stale, true)
	b.Tick()
	// The old build's record: the lists without access_ok_at.
	saver := journal.TransportSaver{T: w.F.As(aohID), Zone: simtest.Zone, Key: w.Key}
	require.NoError(t, journal.PublishApplied(t.Context(), saver, journal.AppliedRecord{
		Host: aohID, Grants: true,
		Accounts: []journal.HostAccount{{Key: stampKey, Source: "google", Display: "a@example.com", State: "ok"}},
	}))
	t0 := w.Now()
	w.Advance(time.Second)
	runNode(t, a)
	err := a.Host.RefreshStamps(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no access stamps")
	assert.False(t, a.Host.StampsSince(t0), "fail closed on an old holder build")
	assert.Equal(t, stale, accessOK(t, a.DB))
}

// TestAOHAccessStampUnmappedSources: a stamped key this host has not
// mapped names its source in UnmappedStampSources, so the daemon holds
// that source's lease rows; mapped, it is gone from the list.
func TestAOHAccessStampUnmappedSources(t *testing.T) {
	w, a, b := stampPair(t)
	seedAccount(t, b.DB, rfc(time.Now().Add(-time.Hour)), true)
	seedAccount(t, a.DB, rfc(time.Now().Add(-31*24*time.Hour)), false)
	b.Tick()
	t0 := w.Now()
	w.Advance(time.Second)
	a.Tick()
	require.True(t, a.Host.StampsSince(t0))
	assert.Equal(t, []string{"google"}, a.Host.UnmappedStampSources())

	mapAccount(t, a.DB)
	a.Tick()
	assert.Empty(t, a.Host.UnmappedStampSources())
}

// blockCleaner holds the tick's last step (the cleaners, after the stamp
// apply) until release is closed.
type blockCleaner struct {
	entered chan struct{}
	release chan struct{}
}

func (c *blockCleaner) Clean(ctx context.Context, _ host.View) error {
	select {
	case c.entered <- struct{}{}:
	default:
	}
	select {
	case <-c.release:
	case <-ctx.Done():
	}
	return nil
}

// TestAOHRefreshStampsSignalledAtApply: the refresh returns once its tick
// applied the stamps, not when the tick's later steps end.
func TestAOHRefreshStampsSignalledAtApply(t *testing.T) {
	bc := &blockCleaner{entered: make(chan struct{}, 1), release: make(chan struct{})}
	w, a, b := pair(t, func(id string, c *host.Config) {
		c.Grants = dbGrants{c.DB}
		c.TickEvery = time.Hour
		if id == primaryID {
			c.Cleaners = []host.Cleaner{bc}
		}
	})
	b.Tick()
	require.True(t, held(b))
	seedAccount(t, b.DB, rfc(time.Now().Add(-time.Hour)), true)
	seedAccount(t, a.DB, rfc(time.Now().Add(-31*24*time.Hour)), true)
	b.Tick()
	t0 := w.Now()
	w.Advance(time.Second)
	runNode(t, a)
	defer close(bc.release) // before runNode's cleanup waits for Run
	<-bc.entered            // the first tick of Run
	bc.release <- struct{}{}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	require.NoError(t, a.Host.RefreshStamps(ctx), "signalled while the cleaner still runs")
	assert.True(t, a.Host.StampsSince(t0))
}
