package host_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/lease"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/simtest"
	"watchtower/internal/hub/transport"
)

// fakeUnlink records the facts it got and says done once told to,
// calling DropHost then.
type fakeUnlink struct {
	facts  []link.UnlinkFacts
	done   bool
	fenced bool
	// fenceOnTick: the tick moves the step to a fenced one.
	fenceOnTick bool
}

func (u *fakeUnlink) Fenced() bool { return u.fenced }

func (u *fakeUnlink) Tick(_ context.Context, f link.UnlinkFacts) (bool, error) {
	u.facts = append(u.facts, f)
	if u.fenceOnTick {
		u.fenced = true
	}
	if !u.done {
		return false, nil
	}
	return true, f.DropHost()
}

// runnerFiles is which of the runner's own files are in dir.
func runnerFiles(dir string) []string {
	var out []string
	for _, n := range []string{lease.StateFileName, host.StateFileName, host.HeldFileName} {
		if _, err := os.Stat(filepath.Join(dir, n)); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// TestAOHFalseNotPermittedKeepsKeys: the relay refusing the AOH's calls
// into the zone (removed, or a relay bug) is "removed suspected": the
// runner keeps everything, erases nothing, and goes on once the relay
// answers again. Only a verified removal record erases (link's tests).
func TestAOHFalseNotPermittedKeepsKeys(t *testing.T) {
	testRemovedSuspected(t, transport.ErrZoneForbidden)
}

// TestAOHZoneMissingGlitchRecovers: the relay saying the zone is missing
// is the same suspicion, and passes the same way.
func TestAOHZoneMissingGlitchRecovers(t *testing.T) {
	testRemovedSuspected(t, transport.ErrNotFound)
}

func testRemovedSuspected(t *testing.T, refusal error) {
	t.Helper()
	u := &fakeUnlink{}
	_, a, b := pair(t, func(id string, c *host.Config) {
		if id == aohID {
			c.Unlink = u
		}
	})
	a.Tick()
	b.Tick()
	before := runnerFiles(b.Dir)
	require.NotEmpty(t, before)

	b.View.SetFail(refusal)
	b.Tick()
	b.Tick()
	assert.True(t, hasReason(b, host.ReasonRemovedSuspected))
	assert.False(t, hasReason(b, host.ReasonRelayUnreachable))
	assert.Equal(t, before, runnerFiles(b.Dir), "nothing erased on a suspicion")
	require.Len(t, u.facts, 3, "the unlink hook runs on every tick")

	b.View.SetFail(nil)
	b.Tick()
	assert.False(t, hasReason(b, host.ReasonRemovedSuspected))

	// The primary is never "removed suspected": a refusal there is the
	// relay's.
	a.View.SetFail(refusal)
	a.Tick()
	assert.False(t, hasReason(a, host.ReasonRemovedSuspected))
}

// TestAOHUnlinkEndsRun: the unlink hook runs with the hub off too (a
// removal goes on over the stopped hub's own connection, the cmd's Relay)
// and gets the lease facts; once it says done Run returns ErrUnlinked and
// writes no held file again.
func TestAOHUnlinkEndsRun(t *testing.T) {
	u := &fakeUnlink{}
	_, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Unlink = u
			c.TickEvery = time.Hour
		}
	})
	b.Tick()
	a.Tick()
	a.HubOff = true
	a.Tick()
	require.Len(t, u.facts, 2)
	assert.NotNil(t, u.facts[0].T)
	assert.Nil(t, u.facts[1].T, "the hub off: no transport")
	assert.False(t, u.facts[1].Held)

	a.HubOff = false
	u.done = true
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := a.Host.Run(ctx)
	require.True(t, errors.Is(err, host.ErrUnlinked), "Run: %v", err)
	assert.Empty(t, runnerFiles(a.Dir), "the runner's files dropped and not written again")
}

// TestAOHUnlinkWaitsForLeaseExpiry: while another host holds the lease the
// hook is told when it runs out.
func TestAOHUnlinkWaitsForLeaseExpiry(t *testing.T) {
	u := &fakeUnlink{}
	_, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Unlink = u
		}
	})
	a.HubOff = true
	b.Tick() // the AOH takes the lease
	require.True(t, held(b))
	a.HubOff = false
	a.Tick()
	last := u.facts[len(u.facts)-1]
	assert.False(t, last.Held)
	assert.False(t, last.WaitUntil.IsZero(), "the lease's expiry is passed on")
}

// TestAOHUnlinkFencesShip: once the removal is written (the unlink says
// fenced) the runner seals nothing more under the zone's key: no lease
// renewal, no journal batch, no applied record, while the key intake (the
// rotation without the AOH) and the unlink hook still run.
func TestAOHUnlinkFencesShip(t *testing.T) {
	u := &fakeUnlink{}
	intake := &countTicker{}
	w, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Unlink = u
			c.KeyIntake = intake
		}
	})
	a.Tick()
	b.Tick()
	require.True(t, held(a))
	write(t, a, "before")
	a.Tick()
	shipped := journalNames(t, w, primaryID)
	require.NotEmpty(t, shipped)
	records := len(w.Records(t, primaryID))

	u.fenced = true
	write(t, a, "after")
	n, facts := intake.n, len(u.facts)
	a.Tick()
	assert.Equal(t, shipped, journalNames(t, w, primaryID), "nothing shipped after the removal")
	assert.Equal(t, records, len(w.Records(t, primaryID)), "no record written after the removal")
	assert.Equal(t, n+1, intake.n, "the key intake still runs")
	assert.Equal(t, facts+1, len(u.facts), "the unlink hook still runs")
	assert.True(t, u.facts[len(u.facts)-1].Held, "the lease is still reported held")
	assert.False(t, held(a), "the writer gate is shut while fenced")
	assertHeldFileNotHeld(t, a)
}

// TestAOHUnlinkFenceShutsTheGateTheSameTick: the unlink hook runs after the
// tick published its held status; a step that goes fenced in it shuts the
// writer gate and rewrites the file at once, not a tick later.
func TestAOHUnlinkFenceShutsTheGateTheSameTick(t *testing.T) {
	u := &fakeUnlink{}
	_, a, b := pair(t, func(id string, c *host.Config) {
		if id == primaryID {
			c.Unlink = u
		}
	})
	a.Tick()
	b.Tick()
	require.True(t, held(a))
	u.fenceOnTick = true
	a.Tick()
	assert.False(t, held(a), "the writer gate is shut the tick the step went fenced")
	assertHeldFileNotHeld(t, a)
}

// TestAOHRefusedWriteOnStandbyIsSuspected: a standby AOH demoted to a
// reader still reads the lease; the refusal of its applied record is the
// same suspicion (not "relay unreachable"), kept on the ticks that write
// nothing, and gone once a write goes through again.
func TestAOHRefusedWriteOnStandbyIsSuspected(t *testing.T) {
	_, a, b := pair(t, nil)
	a.Tick()
	b.Tick()
	require.False(t, held(b))

	b.View.SetSaveFail(transport.ErrZoneForbidden)
	write(t, a, "x") // a change the AOH applies: its applied record changes
	a.Tick()
	b.Tick()
	assert.True(t, hasReason(b, host.ReasonRemovedSuspected))
	assert.False(t, hasReason(b, host.ReasonRelayUnreachable))
	b.Tick()
	assert.True(t, hasReason(b, host.ReasonRemovedSuspected), "kept while writes are refused")

	b.View.SetSaveFail(nil)
	b.Tick()
	b.Tick()
	assert.False(t, hasReason(b, host.ReasonRemovedSuspected))
}

// assertHeldFileNotHeld: the held-status file other processes of the host
// read says not held.
func assertHeldFileNotHeld(t *testing.T, n *simtest.Node) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(n.Dir, host.HeldFileName))
	require.NoError(t, err)
	var s struct {
		Held bool `json:"held"`
	}
	require.NoError(t, json.Unmarshal(raw, &s))
	assert.False(t, s.Held, "the held-status file says held while fenced")
}
