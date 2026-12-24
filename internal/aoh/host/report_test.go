package host_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/simtest"
)

// Task 26: each host's report rides in its applied record; the peer's
// AfterTick sees it with the record's relay time.

// reporting is a pair whose hosts report r[id] and record their snapshots.
func reporting(t *testing.T, r map[string]*journal.HostStatus) (*simtest.World, *simtest.Node, *simtest.Node, map[string]*host.Snapshot) {
	t.Helper()
	snaps := map[string]*host.Snapshot{primaryID: {}, aohID: {}}
	w, a, b := pair(t, func(id string, c *host.Config) {
		c.Report = func() *journal.HostStatus { return r[id] }
		c.AfterTick = func(s host.Snapshot) { *snaps[id] = s }
	})
	return w, a, b, snaps
}

// TestAOHReportReachesPeer: the AOH's report reaches the primary's
// snapshot with its relay time; a changed report is published at once.
func TestAOHReportReachesPeer(t *testing.T) {
	r := map[string]*journal.HostStatus{aohID: {Name: "pi-1", Kind: "pi", Version: "1.0", BackgroundAI: "paused"}}
	w, a, b, snaps := reporting(t, r)
	b.Tick()
	a.Tick()
	require.NotNil(t, snaps[primaryID].Peer)
	assert.Equal(t, "pi-1", snaps[primaryID].Peer.Name)
	assert.Equal(t, "paused", snaps[primaryID].Peer.BackgroundAI)
	assert.Equal(t, w.Now(), snaps[primaryID].PeerSeen)
	assert.Equal(t, lease.Held, snaps[aohID].Lease, "the AOH took the free lease")

	r[aohID] = &journal.HostStatus{Name: "pi-1", Reasons: []string{"llm_route_refused"}}
	w.Advance(time.Second)
	b.Tick()
	a.Tick()
	assert.Equal(t, []string{"llm_route_refused"}, snaps[primaryID].Peer.Reasons, "a changed report goes out at once")
	assert.Equal(t, w.Now(), snaps[primaryID].PeerSeen)
}

// TestAOHUnchangedReportRepublishedWithinAway: an unchanged report is
// saved again within reportEvery, so a live host never looks away (5 min).
func TestAOHUnchangedReportRepublishedWithinAway(t *testing.T) {
	r := map[string]*journal.HostStatus{aohID: {Name: "pi-1"}}
	w, a, b, snaps := reporting(t, r)
	b.Tick()
	a.Tick()
	first := snaps[primaryID].PeerSeen
	w.Advance(2*time.Minute + time.Second)
	b.Tick()
	a.Tick()
	assert.True(t, snaps[primaryID].PeerSeen.After(first), "republished before 5 min")
}

// TestAOHPeerReportSurvivesResendAndRestart: a record written without a
// report (RequestResend) keeps the last report; a restart reads it back
// from the state file.
func TestAOHPeerReportSurvivesResendAndRestart(t *testing.T) {
	r := map[string]*journal.HostStatus{aohID: {Name: "pi-1"}}
	w, a, b, snaps := reporting(t, r)
	b.Tick()
	a.Tick()
	require.NotNil(t, snaps[primaryID].Peer)

	saver := journal.TransportSaver{T: w.F.As(aohID), Zone: simtest.Zone, Key: w.Key}
	require.NoError(t, journal.RequestResend(t.Context(), b.DB, saver, aohID, primaryID, simtest.Link, 1))
	a.Tick()
	require.NotNil(t, snaps[primaryID].Peer, "a record with no report keeps the last one")
	assert.Equal(t, "pi-1", snaps[primaryID].Peer.Name)

	// The restart's AfterTick hook is set again by the pair's edit.
	a.Restart()
	a.Tick()
	require.NotNil(t, snaps[primaryID].Peer)
	assert.Equal(t, "pi-1", snaps[primaryID].Peer.Name)
	assert.False(t, snaps[primaryID].PeerSeen.IsZero(), "the peer's last sign of life survives the restart")
}

// TestAOHAfterTickRunsWithHubOff: the hub off still ends the tick with a
// snapshot (lease unknown, reason hub_off), so the status block is
// rewritten and its as_of moves.
func TestAOHAfterTickRunsWithHubOff(t *testing.T) {
	_, _, b, snaps := reporting(t, map[string]*journal.HostStatus{})
	b.HubOff = true
	b.Tick()
	assert.Equal(t, lease.Unknown, snaps[aohID].Lease)
	assert.Contains(t, snaps[aohID].Status.Reasons, host.ReasonHubOff)
}

// TestAOHRelayDownSnapshotSaysUnreachable: a relay error ends the tick
// with relay_unreachable and the lease unknown.
func TestAOHRelayDownSnapshotSaysUnreachable(t *testing.T) {
	_, _, b, snaps := reporting(t, map[string]*journal.HostStatus{})
	b.View.SetDown(true)
	b.Tick()
	assert.Contains(t, snaps[aohID].Status.Reasons, host.ReasonRelayUnreachable)
	assert.Equal(t, lease.Unknown, snaps[aohID].Lease)
}

// TestAOHPausedBGAIStillRenewsLease (UI spec §2.6): background AI paused on
// the AOH stops its model runs, not the runner: over twice the lease TTL
// it keeps renewing at the same epoch (the Mac away: a present primary
// takes the lease back), and the primary sees paused.
func TestAOHPausedBGAIStillRenewsLease(t *testing.T) {
	r := map[string]*journal.HostStatus{aohID: {Name: "pi-1", BackgroundAI: "paused"}}
	w, a, b, snaps := reporting(t, r)
	b.Tick()
	require.Equal(t, lease.Held, snaps[aohID].Lease)
	epoch := snaps[aohID].Record.Epoch
	for range 2 * int(lease.TTL/time.Minute) {
		w.Advance(time.Minute)
		b.Tick()
	}
	a.Tick()
	assert.Equal(t, lease.Held, snaps[aohID].Lease, "still held")
	assert.Equal(t, epoch, snaps[aohID].Record.Epoch, "renewed, never retaken")
	assert.Equal(t, lease.HeldByOther, snaps[primaryID].Lease)
	require.NotNil(t, snaps[primaryID].Peer)
	assert.Equal(t, "paused", snaps[primaryID].Peer.BackgroundAI)
}

// TestAOHHandbackSnapshotSaysFree: the tick that releases the lease for a
// hand-back shows it free, as the record it just wrote says, not held with
// no holder.
func TestAOHHandbackSnapshotSaysFree(t *testing.T) {
	_, a, b, snaps := reporting(t, nil)
	b.Tick()
	require.Equal(t, lease.Held, snaps[aohID].Lease)
	a.Tick() // asks for the workspace back
	b.Tick() // releases it
	require.True(t, snaps[aohID].RecordOK)
	require.Empty(t, snaps[aohID].Record.Holder, "released")
	assert.Equal(t, lease.Free, snaps[aohID].Lease)
}
