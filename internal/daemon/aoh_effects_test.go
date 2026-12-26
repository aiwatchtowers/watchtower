package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/db"
)

// shippingLease is a fakeLease that is also a ship barrier.
type shippingLease struct {
	*fakeLease
	rows []db.JournalRow
	mark int64
	err  error
}

func (s *shippingLease) ShipThrough(_ context.Context, rows []db.JournalRow, voidMark int64) error {
	s.rows, s.mark = rows, voidMark
	return s.err
}

// TestAOHAutomationsShipThroughIsTheRunners (Task 20): no hub dir → no
// barrier; unlinked → nothing to ship; a finished link → the runner's
// barrier, and with no runner, or one that cannot ship, the effect is
// refused.
func TestAOHAutomationsShipThroughIsTheRunners(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	fl := &fakeLease{}
	require.Nil(t, gateOnly(t, fl, &now).AutomationsShipThrough(), "no hub dir: no barrier")

	unlinked := gateOnly(t, fl, &now)
	unlinked.UseWorkspaceLink(t.TempDir())
	require.NoError(t, unlinked.AutomationsShipThrough()(context.Background(), []db.JournalRow{{Table: "agent_actions", ID: 1}}, 0))

	dir := writeLinkFile(t, "", true)
	d := gateOnly(t, fl, &now)
	d.UseWorkspaceLink(dir)
	ship := d.AutomationsShipThrough()
	d.SetWriterLease(nil)
	require.ErrorIs(t, ship(context.Background(), nil, 0), errNoShipper, "no runner")
	d.SetWriterLease(fl)
	require.ErrorIs(t, ship(context.Background(), nil, 0), errNoShipper, "a lease that cannot ship")

	sl := &shippingLease{fakeLease: fl}
	d.SetWriterLease(sl)
	require.NoError(t, ship(context.Background(), []db.JournalRow{{Table: "agent_actions", ID: 1}}, 7))
	assert.Equal(t, []db.JournalRow{{Table: "agent_actions", ID: 1}}, sl.rows)
	assert.Equal(t, int64(7), sl.mark, "the run's void mark reaches the runner")
	sl.err = errors.New("relay down")
	require.ErrorContains(t, ship(context.Background(), nil, 0), "relay down")
}
