package daemon

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/automations"
)

// TestAOHAutomationsLeaseCarriesEpochAndRole (Task 21): the automations'
// lease probe is nil without a hub dir, Held with epoch 0 while unlinked,
// and on a finished link the lease's held answer with its epoch and this
// host's role; a lease not held answers not held, the role kept (the
// executor still refuses a Mac-only recipe there).
func TestAOHAutomationsLeaseCarriesEpochAndRole(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	fl := &fakeLease{}
	d := gateOnly(t, fl, &now)
	require.Nil(t, d.AutomationsLease(), "no hub dir: no probe")

	d.builtinsSwept.Store(true) // the deferred built-in sweep is not under test
	unlinked := t.TempDir()
	d.UseWorkspaceLink(unlinked)
	probe := d.AutomationsLease()
	require.NotNil(t, probe)
	assert.Equal(t, automations.HostLease{Held: true}, probe(), "unlinked: main's writer, one epoch")

	for _, role := range []string{link.RolePrimary, link.RoleAOH} {
		dir := writeLinkFile(t, "", true)
		d := gateOnly(t, fl, &now)
		d.builtinsSwept.Store(true)
		d.aoh.role = func(string) string { return role }
		d.UseWorkspaceLink(dir)
		probe := d.AutomationsLease()
		fl.held.Store(false)
		assert.Equal(t, automations.HostLease{AOH: role == link.RoleAOH}, probe(), "%s, not held", role)
		fl.held.Store(true)
		assert.Equal(t, automations.HostLease{Held: true, Epoch: 1, AOH: role == link.RoleAOH}, probe(), "%s, held", role)
	}
}

// TestAOHAutomationsLeaseNowIsTheGateInMemory (Task 21): the in-memory
// lease the executor asks inside its finish transaction. Nil without a hub
// dir; Held unlinked; on a finished link the lease's held answer with its
// epoch and the role, the role kept when not held; never a file read or a
// sweep: a link changed on disk is not seen until the probe reads it.
func TestAOHAutomationsLeaseNowIsTheGateInMemory(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	fl := &fakeLease{}
	d := gateOnly(t, fl, &now)
	require.Nil(t, d.AutomationsLeaseNow(), "no hub dir: no snapshot")

	for _, role := range []string{link.RolePrimary, link.RoleAOH} {
		dir := writeLinkFile(t, "", true)
		d := gateOnly(t, fl, &now)
		d.aoh.role = func(string) string { return role }
		fl.held.Store(true)
		d.aoh.hubDir = dir // the link not read yet
		leaseNow := d.AutomationsLeaseNow()
		require.NotNil(t, leaseNow)
		assert.Equal(t, automations.HostLease{}, leaseNow(), "%s, link not read yet: not held", role)
		d.UseWorkspaceLink(dir) // reads the link
		assert.Equal(t, automations.HostLease{Held: true, Epoch: 1, AOH: role == link.RoleAOH}, leaseNow(), "%s, held", role)
		fl.held.Store(false)
		assert.Equal(t, automations.HostLease{AOH: role == link.RoleAOH}, leaseNow(), "%s, lapsed", role)
		d.SetWriterLease(nil)
		fl.held.Store(true)
		assert.Equal(t, automations.HostLease{AOH: role == link.RoleAOH}, leaseNow(), "%s, no lease runner", role)
	}

	unlinked := gateOnly(t, fl, &now)
	unlinked.UseWorkspaceLink(t.TempDir())
	assert.Equal(t, automations.HostLease{Held: true}, unlinked.AutomationsLeaseNow()(), "unlinked: main's writer")
}
