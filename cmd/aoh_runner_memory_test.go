package cmd

import (
	"io"
	"log"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/link"
	aohmemory "watchtower/internal/aoh/memory"
)

// TestAOHRunnerMemoryTickers: the primary's runner ships the memory vault,
// the always-on host's applies it and acks it in its applied record; no
// vault path, no copy.
func TestAOHRunnerMemoryTickers(t *testing.T) {
	s := &aohRunnerStarter{logger: log.New(io.Discard, "", 0), dir: t.TempDir(), vault: t.TempDir()}
	c := host.Config{Zone: "peer/link-1", Self: "hub-mac", Peer: "hub-aoh"}
	ts := s.tickers(&c, link.RolePrimary, nil)
	require.Len(t, ts, 1)
	sh, ok := ts[0].(*aohmemory.Shipper)
	require.True(t, ok)
	assert.Equal(t, "hub-aoh", sh.Peer)
	assert.Nil(t, c.Mem)

	c = host.Config{Zone: "peer/link-1", Self: "hub-aoh", Peer: "hub-mac"}
	ts = s.tickers(&c, link.RoleAOH, nil)
	require.Len(t, ts, 1)
	ap, ok := ts[0].(*aohmemory.Applier)
	require.True(t, ok)
	assert.Equal(t, "hub-aoh", ap.Self)
	assert.Same(t, ap, c.Mem)

	s.vault = ""
	assert.Empty(t, s.tickers(&c, link.RolePrimary, nil))
}
