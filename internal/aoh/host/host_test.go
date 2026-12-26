package host_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/db"
	"watchtower/internal/hub/transport"
	"watchtower/internal/logcanary"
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

// pair is a world with the primary host-a and the always-on host-b.
func pair(t *testing.T, edit func(id string, c *host.Config)) (*simtest.World, *simtest.Node, *simtest.Node) {
	t.Helper()
	w := simtest.New(t, primaryID, aohID)
	node := func(id, other string, role journal.Role) *simtest.Node {
		c := simtest.NodeConfig{ID: id, Peer: other, Primary: primaryID, Role: role}
		if edit != nil {
			c.Edit = func(hc *host.Config) { edit(id, hc) }
		}
		return w.Node(c)
	}
	return w, node(primaryID, aohID, journal.RolePrimary), node(aohID, primaryID, journal.RoleAOH)
}

// write runs one gated phase on n that writes emoji name; it fails the
// test when the phase may not start.
func write(t *testing.T, n *simtest.Node, name string) {
	t.Helper()
	require.True(t, n.Phase(simtest.Emoji(t, name)), "phase on a held lease")
}

func held(n *simtest.Node) bool { _, ok := n.Host.HeldNow(); return ok }

func batchSeqs(t *testing.T, d *sql.DB) []uint64 {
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

// journalNames lists the zone's journal records written by writer.
func journalNames(t *testing.T, w *simtest.World, writer string) []string {
	t.Helper()
	var out []string
	for name := range w.Records(t, writer) {
		if _, h, _, _, err := peer.ParseJournalName(name); err == nil && h == writer {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func appliedRecord(t *testing.T, w *simtest.World, of string) (journal.AppliedRecord, []byte) {
	t.Helper()
	plain := w.Records(t, primaryID)[peer.AppliedPrefix+of]
	require.NotNil(t, plain, "applied/%s published", of)
	var r journal.AppliedRecord
	require.NoError(t, json.Unmarshal(plain, &r))
	return r, plain
}

func hasReason(n *simtest.Node, r string) bool { return slices.Contains(n.Host.Status().Reasons, r) }

// TestAOHHandoverWaitsForFinalSeq: the host taking the lease opens its
// gated phases only once it applied what the last holder wrote — the
// final seq of a hand-back, or the newest batch it sees after an expiry —
// even while the relay has not shown it all yet.
func TestAOHHandoverWaitsForFinalSeq(t *testing.T) {
	t.Run("aoh to primary by hand-back", func(t *testing.T) {
		w, a, b := pair(t, nil)
		b.Tick()
		require.True(t, held(b), "host-b takes the free lease")
		write(t, b, "e1")
		b.Tick()
		a.Tick() // applies seq 1, is caught up and asks for the lease
		require.True(t, w.Lease(t, aohID).HandbackRequested)
		write(t, b, "e2") // a phase that started before b saw the request
		b.Tick()          // ships seq 2, releases with final_seq {host-b: 2}
		rec := w.Lease(t, aohID)
		require.Equal(t, uint64(2), rec.FinalSeq[aohID])
		require.False(t, held(b))

		a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, 2) })
		a.Tick()
		assert.Equal(t, primaryID, w.Lease(t, primaryID).Holder, "host-a took the lease")
		assert.False(t, held(a), "gate closed below the final seq")
		assert.False(t, a.Host.PhaseStart("x"))
		assert.True(t, hasReason(a, host.ReasonCatchingUp))
		assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))

		a.View.SetHide(nil)
		a.Tick()
		assert.True(t, held(a), "gate open once the final seq applied")
		assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, a.DB))
	})

	t.Run("primary to aoh by expiry", func(t *testing.T) {
		w, a, b := pair(t, nil)
		a.Tick()
		require.True(t, held(a))
		write(t, a, "e1")
		a.Tick()
		write(t, a, "e2")
		a.Tick()
		// The relay shows host-b seq 2 but not yet seq 1.
		b.View.SetHide(func(n string) bool { return simtest.JournalOf(n, primaryID, 1) })
		b.Tick()
		require.False(t, held(b))
		// host-a goes away; its lease runs out.
		w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
		b.Tick()
		require.Equal(t, aohID, w.Lease(t, aohID).Holder, "host-b took the expired lease")
		assert.False(t, held(b), "gate closed below the newest batch it saw")
		assert.Empty(t, simtest.Emojis(t, b.DB))

		b.View.SetHide(nil)
		b.Tick()
		assert.True(t, held(b))
		assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, b.DB))
	})
}

// TestAOHHandbackRequestedStopsAfterPhase: a hand-back request stops new
// phases at once, lets the open one finish, then ships its rows and
// releases with them in final_seq.
func TestAOHHandbackRequestedStopsAfterPhase(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	a.Tick()
	require.True(t, w.Lease(t, aohID).HandbackRequested)

	require.True(t, b.Host.PhaseStart("long"))
	simtest.Emoji(t, "e1")(b.DB)
	b.Tick() // sees the request mid-phase
	assert.False(t, held(b), "no new phase once the request is seen")
	assert.False(t, b.Host.PhaseStart("next"))
	assert.True(t, hasReason(b, host.ReasonHandingBack))
	assert.Equal(t, aohID, w.Lease(t, aohID).Holder, "not released under an open phase")
	assert.False(t, w.Lease(t, aohID).ReleasedForHandback)

	b.Host.PhaseEnd()
	b.Tick()
	rec := w.Lease(t, aohID)
	assert.True(t, rec.ReleasedForHandback)
	assert.Equal(t, uint64(1), rec.FinalSeq[aohID], "the phase's rows are in final_seq")
	assert.Len(t, journalNames(t, w, aohID), 1)

	a.Tick()
	assert.True(t, held(a))
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
}

// TestAOHHandbackWaitsForOpenTowerCall: a tower call open when the
// hand-back request is seen (its begun ledger row not yet settled) holds
// the release back like a phase; no call opens once the request is seen;
// the call's settling rows ship in final_seq once it closes.
func TestAOHHandbackWaitsForOpenTowerCall(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	a.Tick()
	require.True(t, w.Lease(t, aohID).HandbackRequested)

	require.True(t, b.Host.CallStart())
	require.True(t, b.Host.CallStart(), "calls overlap")
	simtest.Emoji(t, "e1")(b.DB)
	b.Tick() // sees the request with two calls open
	assert.False(t, held(b))
	assert.False(t, b.Host.CallStart(), "no call opens once the request is seen")
	assert.Equal(t, aohID, w.Lease(t, aohID).Holder, "not released under an open call")

	b.Host.CallEnd()
	b.Tick()
	assert.False(t, w.Lease(t, aohID).ReleasedForHandback, "one call is still open")

	simtest.Emoji(t, "e2")(b.DB) // the last call settles its row
	b.Host.CallEnd()
	b.Tick()
	rec := w.Lease(t, aohID)
	assert.True(t, rec.ReleasedForHandback)
	assert.Equal(t, uint64(2), rec.FinalSeq[aohID], "the row the last call settled ships in final_seq (its own batch)")

	a.Tick()
	assert.True(t, held(a))
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, a.DB))
}

// TestAOHFormatMismatchRefusesHandback: the primary does not ask a holder
// running a newer format for the lease; it says why instead.
func TestAOHFormatMismatchRefusesHandback(t *testing.T) {
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == aohID {
			c.Format = journal.Format + 1
		}
	})
	b.Tick()
	require.True(t, held(b))
	a.Tick()
	a.Tick()
	assert.False(t, w.Lease(t, aohID).HandbackRequested)
	assert.True(t, hasReason(a, host.ReasonFormatMismatch))
	assert.False(t, held(a))
	b.Tick()
	assert.True(t, held(b), "the newer holder keeps the lease")
	assert.True(t, hasReason(b, host.ReasonFormatMismatch), "both hosts show the mismatch")
}

// TestAOHNewerFormatBatchNotApplied: a batch of a newer format is not
// applied; the reader reports format_mismatch and holds nothing.
func TestAOHNewerFormatBatchNotApplied(t *testing.T) {
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == aohID {
			c.Format = journal.Format + 1
		}
	})
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	require.NotEmpty(t, journalNames(t, w, aohID))
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	a.Tick()
	a.Tick()
	assert.NotContains(t, buf.String(), "apply of seq", "skipped before Apply, not retried hot")
	assert.Empty(t, simtest.Emojis(t, a.DB), "the newer batch is not applied")
	assert.True(t, hasReason(a, host.ReasonFormatMismatch))
	assert.False(t, held(a))
}

// TestAOHHandbackWaitsForUndrainedTail: a hand-back does not release while
// one tick's ship rounds leave rows packable; the next tick that drains
// them releases with them in final_seq.
func TestAOHHandbackWaitsForUndrainedTail(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	write(t, b, "e1")
	a.Tick()
	require.True(t, w.Lease(t, aohID).HandbackRequested)

	host.SetMaxShipRounds(t, 0)
	b.Tick()
	assert.False(t, w.Lease(t, aohID).ReleasedForHandback, "not released with a tail left")

	host.SetMaxShipRounds(t, 8)
	b.Tick()
	rec := w.Lease(t, aohID)
	assert.True(t, rec.ReleasedForHandback)
	assert.Equal(t, uint64(1), rec.FinalSeq[aohID])
}

// TestAOHPrunesOnlyBelowPeerApplied: a host drops its shipped batches only
// up to what the peer's applied/ record says it applied.
func TestAOHPrunesOnlyBelowPeerApplied(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	write(t, b, "e2")
	b.Tick()
	require.Equal(t, []uint64{1, 2}, batchSeqs(t, b.DB))

	a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, 2) })
	a.Tick() // applies seq 1 only and publishes it
	b.Tick()
	assert.Equal(t, []uint64{2}, batchSeqs(t, b.DB), "seq 2 kept: not applied by host-a")

	a.View.SetHide(nil)
	a.Tick()
	b.Tick()
	assert.Empty(t, batchSeqs(t, b.DB))
}

// TestAOHPruneWithoutPeerDropsAll: with no peer host nobody needs a
// resend, so every shipped batch goes.
func TestAOHPruneWithoutPeerDropsAll(t *testing.T) {
	w := simtest.New(t, aohID)
	b := w.Node(simtest.NodeConfig{ID: aohID, Primary: primaryID, Role: journal.RoleAOH})
	b.Tick()
	require.True(t, held(b))
	write(t, b, "e1")
	write(t, b, "e2")
	b.Tick()
	assert.Empty(t, batchSeqs(t, b.DB))
	assert.NotEmpty(t, journalNames(t, w, aohID), "the relay keeps the shipped journal")
}

type recCleaner struct {
	mu    sync.Mutex
	views []host.View
	err   error
}

func (c *recCleaner) Clean(_ context.Context, v host.View) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.views = append(c.views, v)
	return c.err
}

// TestAOHPeerPrefixesAreCleaned: each cleaner runs every tick with the
// zone's non-journal records and the peer's applied record; a failing
// cleaner does not stop the next one; the runner never deletes jr/.
func TestAOHPeerPrefixesAreCleaned(t *testing.T) {
	failing := &recCleaner{err: errors.New("boom")}
	c := &recCleaner{}
	w, a, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Cleaners = []host.Cleaner{failing, c}
		}
	})
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	a.Tick()
	b.Tick()
	jr := journalNames(t, w, aohID)
	require.Len(t, jr, 1)

	c.mu.Lock()
	v := c.views[len(c.views)-1]
	n := len(c.views)
	c.mu.Unlock()
	assert.Equal(t, 3, n)
	assert.Len(t, failing.views, 3)
	assert.Equal(t, simtest.Zone, v.Zone)
	assert.NotNil(t, v.T)
	assert.Contains(t, v.Records, peer.LeaseName)
	assert.Contains(t, v.Records, peer.AppliedPrefix+primaryID)
	for name := range v.Records {
		assert.False(t, strings.HasPrefix(name, peer.JournalPrefix), "journal records are not in the view: %s", name)
	}
	require.NotNil(t, v.PeerApplied)
	assert.Equal(t, primaryID, v.PeerApplied.Host)

	for range 3 {
		w.Advance(lease.Renew)
		b.Tick()
		a.Tick()
	}
	assert.Equal(t, jr, journalNames(t, w, aohID), "jr/ never deleted by the runner")
}

type fakeGrants struct {
	accts []journal.HostAccount
	conns []journal.HostConnection
	err   error
}

func (g *fakeGrants) Grants(context.Context) ([]journal.HostAccount, []journal.HostConnection, error) {
	return g.accts, g.conns, g.err
}

// TestAOHAppliedCarriesAccountList: applied/<host> carries the grants'
// accounts and connections; a failing lister keeps the last good list.
func TestAOHAppliedCarriesAccountList(t *testing.T) {
	g := &fakeGrants{
		accts: []journal.HostAccount{
			{Key: "acct-1", Source: "slack", Display: "team-1", State: "signed_in"},
			{Key: "acct-2", Source: "google", Display: "owner@example.com", State: "revoked"},
		},
		conns: []journal.HostConnection{{Name: "docs", URL: "https://mcp.example.com/sse", State: "error"}},
	}
	good := g.accts
	g.err = errors.New("grants locked")
	w, _, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Grants = g
		}
	})
	b.Tick()
	r, _ := appliedRecord(t, w, aohID)
	assert.False(t, r.Grants, "no good read yet: the list is unknown, not empty")
	assert.Empty(t, r.Accounts)

	g.err, g.accts = nil, good
	w.Advance(lease.Renew)
	b.Tick()
	r, _ = appliedRecord(t, w, aohID)
	assert.True(t, r.Grants)
	assert.Equal(t, g.accts, r.Accounts)
	assert.Equal(t, g.conns, r.Connections)

	g.err = errors.New("grants locked")
	w.Advance(lease.Renew)
	b.Tick()
	r, _ = appliedRecord(t, w, aohID)
	assert.True(t, r.Grants)
	assert.Equal(t, g.accts, r.Accounts, "last good list kept")

	g.err = nil
	g.accts = g.accts[:1]
	b.Tick()
	r, _ = appliedRecord(t, w, aohID)
	assert.Equal(t, g.accts, r.Accounts, "a changed list is published at once")
}

// TestAOHAppliedAccountListHasNoSecrets: the account list carries T24's
// fields and one of three states only — no other field, no free-form state — and the
// relay stores it sealed.
func TestAOHAppliedAccountListHasNoSecrets(t *testing.T) {
	secret := "xoxp-not-a-real-token"
	g := &fakeGrants{
		accts: []journal.HostAccount{{Key: "acct-1", Source: "slack", Display: "team-1", State: "signed_in token=" + secret}},
		conns: []journal.HostConnection{{Name: "docs", URL: "https://mcp.example.com/sse", State: secret}},
	}
	w, _, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Grants = g
		}
	})
	b.Tick()
	_, plain := appliedRecord(t, w, aohID)
	assert.NotContains(t, string(plain), secret)
	var raw struct {
		Accounts    []map[string]any `json:"accounts"`
		Connections []map[string]any `json:"connections"`
	}
	require.NoError(t, json.Unmarshal(plain, &raw))
	require.Len(t, raw.Accounts, 1)
	require.Len(t, raw.Connections, 1)
	assert.ElementsMatch(t, []string{"key", "source", "display", "state"}, keys(raw.Accounts[0]))
	assert.ElementsMatch(t, []string{"name", "url", "state"}, keys(raw.Connections[0]))
	assert.Equal(t, "error", raw.Accounts[0]["state"], "a free-form state reads as error")
	assert.Equal(t, "error", raw.Connections[0]["state"])

	b2, err := w.F.As(primaryID).Changes(t.Context(), simtest.Zone, 0)
	require.NoError(t, err)
	for _, s := range b2.Changed {
		if s.Name == peer.AppliedPrefix+aohID {
			assert.NotContains(t, string(s.Envelope), "acct-1", "sealed on the relay")
		}
	}
}

func keys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// A restart while the takeover gate is closed keeps its target: the new
// process does not open on a pull that no longer shows the batch it waits
// for.
func TestAOHRestartMidGateKeepsGate(t *testing.T) {
	w, a, b := pair(t, nil)
	a.Tick()
	write(t, a, "e1")
	a.Tick()
	write(t, a, "e2")
	a.Tick()
	b.View.SetHide(func(n string) bool { return simtest.JournalOf(n, primaryID, 1) })
	b.Tick()
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	require.Equal(t, aohID, w.Lease(t, aohID).Holder)
	require.False(t, held(b))

	b.Restart()
	b.View.SetHide(func(n string) bool { return simtest.JournalOf(n, primaryID, 1, 2) })
	b.Tick()
	assert.False(t, held(b), "the gate's target survives the restart")

	b.View.SetHide(nil)
	b.Tick()
	assert.True(t, held(b))
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, b.DB))
}

// A crash between the pull and the apply leaves the cursor below the
// batches: the next process pulls them again and applies them.
func TestAOHRestartBetweenPullAndApplyRepulls(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	host.SetAfterPull(a.Host, func() error { return errors.New("killed") })
	a.Tick()
	require.Empty(t, simtest.Emojis(t, a.DB))
	a.Restart()
	a.Tick()
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
}

// A damaged state file is dropped: the runner starts over from a pull
// from 0 and keeps working.
func TestAOHDamagedStateFileStartsOver(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	a.Tick()
	require.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
	require.NoError(t, os.WriteFile(filepath.Join(a.Dir, host.StateFileName), []byte("{not json"), 0o600))
	a.Restart()
	write(t, b, "e2")
	b.Tick()
	a.Tick()
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, a.DB))
	assert.NotContains(t, a.Host.Status().Reasons, host.ReasonRelayUnreachable)
}

// With the relay down a tick is Unknown: nothing is pulled, applied,
// shipped or published; a holder keeps its lease only until the lease's
// own deadline.
func TestAOHRelayDownIsUnknownAndWritesNothing(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	before := w.Records(t, primaryID)

	a.View.SetDown(true)
	b.View.SetDown(true)
	write(t, b, "e2")
	a.Tick()
	b.Tick()
	assert.Equal(t, before, w.Records(t, primaryID), "nothing reached the relay")
	assert.Empty(t, simtest.Emojis(t, a.DB))
	assert.True(t, hasReason(a, host.ReasonRelayUnreachable))
	assert.False(t, a.Host.Status().Held)
	assert.True(t, held(b), "within the lease's deadline")

	w.Advance(lease.TTL)
	b.Tick()
	assert.False(t, held(b), "past the deadline without the relay")
	assert.False(t, b.Host.PhaseStart("x"))
}

// With the hub off (no transport) the runner fails closed at once.
func TestAOHHubOffIsNotHeld(t *testing.T) {
	_, _, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	b.HubOff = true
	b.Tick()
	assert.False(t, held(b))
	assert.True(t, hasReason(b, host.ReasonHubOff))
}

// After the hand-back release the host writes nothing more: no phase
// starts, and a row written past the fence never ships.
func TestAOHFencedAfterReleaseStopsWrites(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	a.Tick()
	b.Tick() // releases
	require.True(t, w.Lease(t, aohID).ReleasedForHandback)
	jr := journalNames(t, w, aohID)

	assert.False(t, held(b))
	assert.False(t, b.Host.PhaseStart("x"))
	simtest.Emoji(t, "late")(b.DB) // a writer that ignored the gate
	a.Tick()
	b.Tick()
	b.Tick()
	assert.Equal(t, jr, journalNames(t, w, aohID), "nothing ships past the fence")
	assert.NotContains(t, simtest.Emojis(t, a.DB), "late")
	var void int
	require.NoError(t, b.DB.QueryRow(`SELECT COUNT(*) FROM handback_skipped WHERE tbl = 'custom_emojis' AND reason = 'fenced_void'`).Scan(&void))
	assert.Equal(t, 1, void, "the late row is void: written after the last held tick")
}

// TestFILES01_AOHHostLogsNoRecordText: the runner logs ids and counts
// only — no row text, no account key, no state text — through a whole
// hand-over.
func TestFILES01_AOHHostLogsNoRecordText(t *testing.T) {
	sink := logcanary.Capture(t)
	g := &fakeGrants{
		accts: []journal.HostAccount{{Key: logcanary.Text("account"), Source: "slack", Display: logcanary.Text("display"), State: logcanary.Text("state")}},
	}
	failing := &recCleaner{err: errors.New("cleaner failed")}
	w, a, b := pair(t, func(id string, hc *host.Config) {
		hc.Grants = g
		hc.Cleaners = []host.Cleaner{failing}
	})
	b.Tick()
	write(t, b, logcanary.Text("emoji"))
	b.Tick()
	a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, 1) })
	a.Tick()
	a.View.SetHide(nil)
	a.Tick()
	write(t, b, logcanary.Text("emoji2"))
	b.Tick()
	a.Tick()
	g.err = errors.New("grants failed")
	w.Advance(lease.Renew)
	b.Tick()
	a.Tick()
	require.Len(t, simtest.Emojis(t, a.DB), 2)
	require.NotEmpty(t, sink.String())
	sink.AssertClean(t)
}

// TestAOHResendOfPrunedSeqServedOnce: a resend ask from a seq this host no
// longer stores (pruned after the peer applied it, or purged) re-ships the
// seqs it still has and is served once, not retried every tick; the asker
// past its orphan wait goes on without the missing seq (journal.Apply).
func TestAOHResendOfPrunedSeqServedOnce(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	write(t, b, "e2")
	b.Tick()
	a.View.SetHide(func(n string) bool { return simtest.JournalOf(n, aohID, 2) })
	a.Tick() // applies seq 1 only
	b.Tick() // prunes seq 1
	require.Equal(t, []uint64{2}, batchSeqs(t, b.DB))

	saver := journal.TransportSaver{T: w.F.As(primaryID), Zone: simtest.Zone, Key: w.Key}
	require.NoError(t, journal.RequestResend(t.Context(), a.DB, saver, primaryID, aohID, simtest.Link, 1))

	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	b.Tick()
	b.Tick()
	b.Tick()
	out := buf.String()
	assert.Equal(t, 1, strings.Count(out, "aoh host: resent seqs"), "served once: %s", out)
	assert.NotContains(t, out, "no rows", "a gone seq is no error")
}

// TestAOHRegainedLeaseVoidsGapWrites: a phase that outlived a lease loss
// (relay gone past the deadline) writes after the cut-off; when the host
// regains the lease, that write is void and never ships under the new
// epoch (AOH-04), while the rows shipped before the loss stay.
func TestAOHRegainedLeaseVoidsGapWrites(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	require.True(t, b.Host.PhaseStart("long"))
	b.View.SetDown(true)
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	require.False(t, held(b))
	simtest.Emoji(t, "late")(b.DB)
	b.Host.PhaseEnd()

	b.View.SetDown(false)
	b.Tick()
	require.True(t, held(b), "regained")
	b.Tick()
	a.Tick()
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB), "the gap write is void")
}

// TestAOHHandbackLatchedBeforePull: from the lease read that sees the
// request, no phase starts, also while that tick's pull and apply run.
func TestAOHHandbackLatchedBeforePull(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	a.Tick()
	require.True(t, w.Lease(t, aohID).HandbackRequested)
	var started bool
	host.SetAfterPull(b.Host, func() error {
		started = b.Host.PhaseStart("x")
		return nil
	})
	b.Tick()
	assert.False(t, started, "no phase starts during the pull")
}

// TestAOHTakeoverGateOpensOnlyOnceSaved: a takeover gate the state file
// could not take stays closed on every tick until a save succeeds.
func TestAOHTakeoverGateOpensOnlyOnceSaved(t *testing.T) {
	_, _, b := pair(t, nil)
	require.NoError(t, os.Chmod(b.Dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(b.Dir, 0o700) })
	b.Tick()
	assert.False(t, held(b), "the gate is not saved")
	b.Tick()
	assert.False(t, held(b), "still not saved: still closed")
	require.NoError(t, os.Chmod(b.Dir, 0o700))
	b.Tick()
	assert.True(t, held(b))
}

// TestAOHExpiredPullCursorReadsFromZero: a journal cursor the relay no
// longer keeps reads the zone again from 0; the applied seqs are not
// applied twice and the new one is.
func TestAOHExpiredPullCursorReadsFromZero(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	write(t, b, "e1")
	b.Tick()
	a.Tick()
	require.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
	write(t, b, "e2")
	b.Tick()
	var top uint64
	for since := uint64(0); ; {
		bt, err := w.F.As(primaryID).Changes(t.Context(), simtest.Zone, since)
		require.NoError(t, err)
		top, since = bt.NewSeq, bt.NewSeq
		if !bt.More {
			break
		}
	}
	w.F.ExpireBefore(simtest.Zone, top)
	a.Tick()
	assert.Equal(t, []string{"e1", "e2"}, simtest.Emojis(t, a.DB))
}

// TestAOHSuspendUnderTTLKeepsUnshippedWrites: a suspend shorter than the
// TTL makes the lease locally unknown but not lost: the renewal holds the
// same epoch, no void pass runs, and a row written before the suspend
// ships.
func TestAOHSuspendUnderTTLKeepsUnshippedWrites(t *testing.T) {
	var slept time.Duration
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == aohID {
			mono := c.HostClocks.Mono
			c.HostClocks.Mono = func() time.Duration { return mono() - slept }
		}
	})
	b.Tick()
	require.True(t, held(b))
	epoch := w.Lease(t, aohID).Epoch
	write(t, b, "e1") // not shipped yet
	w.Advance(2 * time.Minute)
	slept = 2 * time.Minute
	require.False(t, held(b), "a suspend: locally unknown")
	b.Tick()
	require.True(t, held(b))
	require.Equal(t, epoch, w.Lease(t, aohID).Epoch, "renewed, not retaken")
	b.Tick()
	a.Tick()
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB), "the write before the suspend ships")
}

// TestAOHRestartAfterLossStillVoidsGapWrites: the void pass is owed across
// a restart: a process that holds again at a new epoch after the old one
// ran out (relay down, then a restart) still voids the rows written after
// the old cut.
func TestAOHRestartAfterLossStillVoidsGapWrites(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	write(t, b, "e1")
	b.Tick()
	require.True(t, b.Host.PhaseStart("long"))
	b.View.SetDown(true)
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	simtest.Emoji(t, "late")(b.DB)
	b.Host.PhaseEnd()

	b.Restart()
	b.View.SetDown(false)
	b.Tick()
	require.True(t, held(b), "held again at a new epoch")
	b.Tick()
	a.Tick()
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB), "the gap write is void")
}

// TestAOHHandbackWaitsForVoidPass: a hand-back request at a new epoch does
// not release while the void pass owed for the lease gap fails: a ship then
// would pack under the old cut and leave the gap's fenced rows out of
// final_seq. Once the void pass runs, the hand-back goes through.
func TestAOHHandbackWaitsForVoidPass(t *testing.T) {
	w, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	b.View.SetDown(true)
	w.Advance(lease.TTL + lease.MaxSkew + lease.Renew)
	b.Tick()
	simtest.Emoji(t, "late")(b.DB)

	fail := errors.New("void pass failed")
	host.SetBeforeVoid(b.Host, func() error { return fail })
	b.View.SetDown(false)
	b.Tick() // held again at a new epoch, the void pass fails
	a.Tick() // the primary asks for it back
	require.True(t, w.Lease(t, aohID).HandbackRequested)
	b.Tick()
	b.Tick()
	assert.False(t, w.Lease(t, aohID).ReleasedForHandback, "no hand-back while the void pass is owed")

	host.SetBeforeVoid(b.Host, nil)
	b.Tick()
	b.Tick()
	assert.True(t, w.Lease(t, aohID).ReleasedForHandback)
	a.Tick()
	assert.Empty(t, simtest.Emojis(t, a.DB), "the gap write is void")
}

type countTicker struct {
	n        int
	err      error
	deadline bool
}

func (c *countTicker) Tick(ctx context.Context, _ transport.Transport) error {
	c.n++
	_, c.deadline = ctx.Deadline()
	return c.err
}

// TestAOHTickersRunInAnyRole: a host-local ticker (T24's sign-in flows)
// runs on every tick that reaches the relay, held or standby; its error is
// logged and the tick goes on.
func TestAOHTickersRunInAnyRole(t *testing.T) {
	ka, kb := &countTicker{}, &countTicker{err: errors.New("flow failed")}
	_, a, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Tickers = []host.Ticker{kb}
		} else {
			hc.Tickers = []host.Ticker{ka}
		}
	})
	b.Tick()
	require.True(t, held(b))
	write(t, b, "e1")
	b.Tick()
	a.Tick()
	assert.Equal(t, 2, kb.n, "the holder ticks it, and its error stops nothing")
	assert.True(t, kb.deadline, "each step runs under a time budget")
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
	assert.Equal(t, 1, ka.n, "a standby host ticks it too")
}

type countOffline struct {
	n        int
	deadline bool
}

func (c *countOffline) RunOffline(ctx context.Context) error {
	c.n++
	_, c.deadline = ctx.Deadline()
	return errors.New("step failed")
}

// TestAOHOfflineStepsRunEveryTick: a host-local database step (the purge
// conversion) runs on every tick, with the hub off and with the relay down
// too; its error is logged and the tick goes on.
func TestAOHOfflineStepsRunEveryTick(t *testing.T) {
	o := &countOffline{}
	_, _, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Offline = []host.OfflineStep{o}
		}
	})
	b.Tick()
	require.True(t, held(b), "its error stops nothing")
	b.View.SetDown(true)
	b.Tick()
	b.View.SetDown(false)
	b.HubOff = true
	b.Tick()
	assert.Equal(t, 3, o.n)
	assert.True(t, o.deadline, "each step runs under a time budget")
}

// countApplier counts its calls and what held said in each.
type countApplier struct {
	held     []bool
	err      error
	deadline bool
	write    func()
}

func (c *countApplier) Apply(ctx context.Context, _ transport.Transport, held func() bool) error {
	c.held = append(c.held, held())
	_, c.deadline = ctx.Deadline()
	if c.write != nil {
		c.write()
	}
	return c.err
}

// TestAOHAppliersRunOnlyWhileHeld: an applier (T18's owner actions) runs
// on the ticks that hold, after the takeover gate and before the ship, so
// what it writes ships in the same tick; never on a standby host; its
// error is logged and the tick goes on.
func TestAOHAppliersRunOnlyWhileHeld(t *testing.T) {
	var bDB *sql.DB
	pa := &countApplier{}
	pb := &countApplier{err: errors.New("apply failed")}
	_, a, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			bDB = hc.DB
			hc.Appliers = []host.Applier{pb}
		} else {
			hc.Appliers = []host.Applier{pa}
		}
	})
	pb.write = func() {
		if len(pb.held) == 1 {
			simtest.Emoji(t, "from-applier")(bDB)
		}
	}
	b.Tick()
	require.True(t, held(b))
	a.Tick()
	assert.Equal(t, []bool{true}, pb.held, "the holder runs it, held inside")
	assert.True(t, pb.deadline, "under a time budget")
	assert.Equal(t, []string{"from-applier"}, simtest.Emojis(t, a.DB), "shipped in the tick that wrote it")
	assert.Empty(t, pa.held, "a standby host never runs it")
}

type fakeMem struct{ v uint64 }

func (m *fakeMem) MemApplied() uint64 { return m.v }

// TestAOHAppliedCarriesMemAck: applied/<aoh> carries the memory vault copy
// the AOH applied (Task 23's Applier), published at once when it changes.
func TestAOHAppliedCarriesMemAck(t *testing.T) {
	m := &fakeMem{}
	w, _, b := pair(t, func(id string, hc *host.Config) {
		if id == aohID {
			hc.Mem = m
		}
	})
	b.Tick()
	r, _ := appliedRecord(t, w, aohID)
	assert.Zero(t, r.Mem)
	m.v = 3
	b.Tick()
	r, _ = appliedRecord(t, w, aohID)
	assert.Equal(t, uint64(3), r.Mem)
}

// rotRing is a key ring the test rotates.
type rotRing struct {
	mu   sync.Mutex
	keys map[uint32]peer.WorkspaceKey
	cur  uint32
}

func newRotRing(k peer.WorkspaceKey) *rotRing {
	return &rotRing{keys: map[uint32]peer.WorkspaceKey{k.Epoch: k}, cur: k.Epoch}
}

func (r *rotRing) Key(e uint32) (peer.WorkspaceKey, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	k, ok := r.keys[e]
	return k, ok
}

func (r *rotRing) Current() (peer.WorkspaceKey, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.keys[r.cur], true
}

func (r *rotRing) rotate() uint32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := peer.NewWorkspaceKey()
	k.ID, k.Epoch = r.keys[r.cur].ID, r.cur+1
	r.keys[k.Epoch], r.cur = k, k.Epoch
	return k.Epoch
}

// sealedEpochs is the epoch each long-lived record is sealed under.
func sealedEpochs(t *testing.T, w *simtest.World) map[string]uint32 {
	t.Helper()
	out := map[string]uint32{}
	var since uint64
	for {
		b, err := w.F.As(primaryID).Changes(t.Context(), simtest.Zone, since)
		require.NoError(t, err)
		for _, s := range b.Changed {
			if s.Name == peer.LeaseName || strings.HasPrefix(s.Name, peer.AppliedPrefix) {
				e, err := peer.SealedEpoch(s.Envelope)
				require.NoError(t, err)
				out[s.Name] = e
			}
		}
		for _, n := range b.Deleted {
			delete(out, n)
		}
		since = b.NewSeq
		if !b.More {
			return out
		}
	}
}

// TestAOHLongLivedRecordsReencryptedOnRotation: after a rotation the
// lease (its holder), and each applied/<host> (its writer) are sealed
// again under the new epoch on their next tick — so the old epoch can be
// dropped once 30 days pass.
func TestAOHLongLivedRecordsReencryptedOnRotation(t *testing.T) {
	var ring *rotRing
	w, a, b := pair(t, func(_ string, hc *host.Config) { hc.Keys = ring })
	ring = newRotRing(w.Key)
	a.Restart()
	b.Restart()
	a.Tick()
	b.Tick()
	before := sealedEpochs(t, w)
	require.Contains(t, before, peer.LeaseName)
	require.Contains(t, before, peer.AppliedPrefix+primaryID)
	require.Contains(t, before, peer.AppliedPrefix+aohID)
	next := ring.rotate()
	w.Advance(lease.Renew + time.Second)
	a.Tick()
	b.Tick()
	for name, e := range sealedEpochs(t, w) {
		assert.Equal(t, next, e, "%s still on the old epoch", name)
	}
}

// TestAOHReencryptResumesAfterCrash: a host killed right after the
// rotation (nothing re-sealed yet) seals its records under the new epoch
// on its first tick after the start.
func TestAOHReencryptResumesAfterCrash(t *testing.T) {
	var ring *rotRing
	w, a, b := pair(t, func(_ string, hc *host.Config) { hc.Keys = ring })
	ring = newRotRing(w.Key)
	a.Restart()
	b.Restart()
	a.Tick()
	b.Tick()
	next := ring.rotate()
	b.View.SetDown(true)
	b.Tick() // the AOH's re-seal does not reach the relay
	b.View.SetDown(false)
	b.Restart() // and it is killed
	w.Advance(lease.Renew + time.Second)
	a.Tick()
	b.Tick()
	for name, e := range sealedEpochs(t, w) {
		assert.Equal(t, next, e, "%s still on the old epoch after the restart", name)
	}
}

// intakeTicker stands in for Task 34's key keeper: it copies the epochs
// of from that into lacks, counting its runs.
type intakeTicker struct {
	from, into *rotRing
	runs       int
	err        error // returned once, after the copy
}

func (k *intakeTicker) Tick(context.Context, transport.Transport) (err error) {
	k.runs++
	err, k.err = k.err, nil
	k.from.mu.Lock()
	defer k.from.mu.Unlock()
	k.into.mu.Lock()
	defer k.into.mu.Unlock()
	for e, key := range k.from.keys {
		k.into.keys[e] = key
		if e > k.into.cur {
			k.into.cur = e
		}
	}
	return err
}

// TestAOHKeyIntakeRunsBeforeTheLease: the AOH slept through a rotation and
// the primary renewed the lease under the new epoch. Its key intake runs
// before the lease is read, so the tick that brings the keybox also opens
// the lease (a ticker after the lease never runs: the unreadable lease
// ends the tick).
func TestAOHKeyIntakeRunsBeforeTheLease(t *testing.T) {
	var primRing, aohRing *rotRing
	var intake *intakeTicker
	w, a, b := pair(t, func(id string, hc *host.Config) {
		if id == primaryID {
			hc.Keys = primRing
			return
		}
		hc.Keys = aohRing
		hc.KeyIntake = intake
	})
	primRing, aohRing = newRotRing(w.Key), newRotRing(w.Key)
	intake = &intakeTicker{from: primRing, into: aohRing}
	a.Restart()
	b.Restart()
	a.Tick()
	b.Tick()
	next := primRing.rotate()
	w.Advance(lease.Renew + time.Second)
	a.Tick()
	require.Equal(t, next, sealedEpochs(t, w)[peer.LeaseName], "the primary renewed the lease under the new epoch")
	runs := intake.runs
	b.Tick()
	assert.Greater(t, intake.runs, runs)
	assert.NotContains(t, b.Host.Status().Reasons, host.ReasonRelayUnreachable, "the lease opened in the same tick")
	assert.Equal(t, next, sealedEpochs(t, w)[peer.AppliedPrefix+aohID], "and the AOH sealed its record under the new epoch")
}

// TestAOHNothingSealedUnderAnEpochNotDurable: a key intake whose ring
// write is not confirmed on disk (peer.ErrNotDurable) ends the tick, so no
// lease or applied record is sealed under an epoch a power cut may take
// back; the next tick, confirmed, seals under it.
func TestAOHNothingSealedUnderAnEpochNotDurable(t *testing.T) {
	var primRing, aohRing *rotRing
	var intake *intakeTicker
	w, a, b := pair(t, func(id string, hc *host.Config) {
		if id == primaryID {
			hc.Keys = primRing
			return
		}
		hc.Keys = aohRing
		hc.KeyIntake = intake
	})
	primRing, aohRing = newRotRing(w.Key), newRotRing(w.Key)
	intake = &intakeTicker{from: primRing, into: aohRing}
	a.Restart()
	b.Restart()
	a.Tick()
	b.Tick()
	old := sealedEpochs(t, w)[peer.AppliedPrefix+aohID]
	next := primRing.rotate()
	intake.err = fmt.Errorf("adding: %w", peer.ErrNotDurable)
	w.Advance(lease.Renew + time.Second)
	b.Tick()
	assert.Equal(t, old, sealedEpochs(t, w)[peer.AppliedPrefix+aohID], "sealed under an epoch not yet durable")
	b.Tick()
	assert.Equal(t, next, sealedEpochs(t, w)[peer.AppliedPrefix+aohID], "the confirmed epoch is used")
}

// TestAOHApplyFailureShowsInReasons: a batch whose Apply fails leaves
// apply_failed in the reader's status while it keeps failing; the tick
// that applies it clears it.
func TestAOHApplyFailureShowsInReasons(t *testing.T) {
	_, a, b := pair(t, nil)
	b.Tick()
	require.True(t, held(b))
	// The apply's own marker write fails: the whole batch rolls back (a
	// refused data row would be skipped, not failed).
	_, err := a.DB.Exec(`CREATE TRIGGER aoh_test_refuse BEFORE INSERT ON handback_applying
		BEGIN SELECT RAISE(ABORT, 'refused by the test'); END`)
	require.NoError(t, err)
	write(t, b, "e1")
	b.Tick()

	a.Tick()
	assert.True(t, hasReason(a, host.ReasonApplyFailed))
	assert.Empty(t, simtest.Emojis(t, a.DB))
	a.Tick()
	assert.True(t, hasReason(a, host.ReasonApplyFailed), "kept while the failure persists")

	_, err = a.DB.Exec(`DROP TRIGGER aoh_test_refuse`)
	require.NoError(t, err)
	a.Tick()
	assert.False(t, hasReason(a, host.ReasonApplyFailed), "cleared by the tick that applies")
	assert.Equal(t, []string{"e1"}, simtest.Emojis(t, a.DB))
}
