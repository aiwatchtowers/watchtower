package cmd

import (
	"io"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	aohconfig "watchtower/internal/aoh/config"
	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/oauth"
	"watchtower/internal/db"
)

// TestAOHRunnerSeeder: the always-on host's runner starts with its gate
// shut until its first seed; the primary's is open, and holds every ship
// until its config record is in the zone only when it publishes one.
func TestAOHRunnerSeeder(t *testing.T) {
	d := db.OpenTestDB(t).DB
	s := &aohRunnerStarter{ctx: t.Context(), logger: log.New(io.Discard, "", 0), dir: t.TempDir(), vault: t.TempDir()}

	c := host.Config{DB: d, HubDir: s.dir, Zone: "peer/link-1", Self: "hub-aoh", Peer: "hub-mac", Role: journal.RoleAOH, BaselineID: "link-1"}
	c.Tickers = s.tickers(&c, link.RoleAOH, nil)
	sd, err := s.seeder(&c, link.RoleAOH)
	require.NoError(t, err)
	ok, why := sd.Ready()
	assert.False(t, ok)
	assert.Equal(t, host.ReasonSeeding, why)
	assert.False(t, sd.HoldShip())

	c = host.Config{DB: d, HubDir: s.dir, Zone: "peer/link-1", Self: "hub-mac", Peer: "hub-aoh", Role: journal.RolePrimary, BaselineID: "link-1"}
	c.Tickers = s.tickers(&c, link.RolePrimary, nil)
	sd, err = s.seeder(&c, link.RolePrimary)
	require.NoError(t, err)
	ok, _ = sd.Ready()
	assert.True(t, ok)
	assert.False(t, sd.HoldShip(), "no config publisher, nothing to wait for")

	s.settings = func(role, zone string, ks oauth.Keys) host.Ticker {
		return &aohconfig.Publisher{Zone: zone}
	}
	c.Tickers = s.tickers(&c, link.RolePrimary, nil)
	sd, err = s.seeder(&c, link.RolePrimary)
	require.NoError(t, err)
	assert.True(t, sd.HoldShip(), "the config record goes first")
}
