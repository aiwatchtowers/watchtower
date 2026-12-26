package host

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/lease"
)

// TestAOHRepeatedResendKeepsOrphanClock: a resend repeated every
// ResendAfter keeps the first ask's time for Apply's orphan rule, so a
// batch waiting on a seq that never comes is set aside after OrphanAfter.
func TestAOHRepeatedResendKeepsOrphanClock(t *testing.T) {
	h := &Host{}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for i := range 7 {
		h.addAsk("host-a", "b1", 5, t0.Add(time.Duration(i)*journal.ResendAfter))
	}
	assert.Equal(t, t0.Add(6*journal.ResendAfter), h.st.Asks[0].AskedAt, "the cadence follows the last ask")
	assert.Equal(t, t0, h.askedAt("host-a", "b1", 7), "the orphan clock runs from the first")
	assert.Greater(t, 6*journal.ResendAfter, journal.OrphanAfter-time.Nanosecond)

	h.st.Asks[0].FirstAt = time.Time{} // a state file from before FirstAt
	assert.Equal(t, t0.Add(6*journal.ResendAfter), h.askedAt("host-a", "b1", 7))
}

// TestAOHWidenedResendStartsItsClock: an ask widened down to a seq never
// asked for starts the orphan clock again, so that seq gets its full
// grace before Apply sets a batch waiting on it aside.
func TestAOHWidenedResendStartsItsClock(t *testing.T) {
	h := &Host{}
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h.addAsk("host-a", "b1", 5, t0)
	h.addAsk("host-a", "b1", 5, t0.Add(journal.ResendAfter))
	late := t0.Add(journal.OrphanAfter)
	h.addAsk("host-a", "b1", 4, late)
	assert.Equal(t, uint64(4), h.st.Asks[0].From)
	assert.Equal(t, late, h.askedAt("host-a", "b1", 4))
}

// TestAOHTakeoverGateAsksTail: a gate waiting for a writer's tail with
// nothing of that writer in the pull asks for it once ResendAfter passed
// with no progress, and again every ResendAfter (a resend that expired
// again); a writer whose seqs are in the pull waiting (a sign-in, a gap)
// is not asked; progress restarts the clock.
func TestAOHTakeoverGateAsksTail(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	h := &Host{cfg: Config{BaselineID: "b1"}}
	h.st.Takeover = &takeover{Epoch: 1, Target: map[string]uint64{"host-a": 5}}
	tick := func(applied uint64, now time.Time, inPull bool) {
		t.Helper()
		r := &tickResult{rec: lease.Record{Epoch: 1}, applied: map[[2]string]uint64{{"host-a", "b1"}: applied}, relayNow: now}
		if inPull {
			r.markInPull("host-a")
		}
		require.NoError(t, h.gate(t.Context(), r))
	}
	tick(2, t0, false)
	assert.Empty(t, h.st.Asks, "the clock just started")

	t1 := t0.Add(journal.ResendAfter + time.Second)
	tick(3, t1, false)
	assert.Empty(t, h.st.Asks, "progress restarts the clock")

	t2 := t1.Add(journal.ResendAfter + time.Second)
	tick(3, t2, true)
	assert.Empty(t, h.st.Asks, "seqs in the pull have their own rule")

	tick(3, t2, false)
	require.Len(t, h.st.Asks, 1)
	assert.Equal(t, uint64(4), h.st.Asks[0].From)

	later := t2.Add(journal.ResendAfter)
	tick(3, later, false)
	assert.Equal(t, later, h.st.Asks[0].AskedAt, "asked again")
	assert.Equal(t, t2, h.st.Asks[0].FirstAt)
}
