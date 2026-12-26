package host

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestAOHHoldBoundToZone (#3126 item 3): the hold a runner keeps across
// restarts (HeldEpoch, VoidAfter, the takeover gate) lives in the state
// file bound to its zone and host, so a host relinked into another zone
// (a new link: transport.PeerZone of a new link id) starts with no hold
// and no void cut from the old link, while the same zone keeps them.
func TestAOHHoldBoundToZone(t *testing.T) {
	path := filepath.Join(t.TempDir(), StateFileName)
	f := &stateFile{path: path, syncDir: syncDir}
	st := loadState(path, "zone-1", "host-b")
	st.HeldEpoch = 4
	st.VoidAfter = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	st.Takeover = &takeover{}
	require.NoError(t, f.save(st))

	same := loadState(path, "zone-1", "host-b")
	assert.Equal(t, uint64(4), same.HeldEpoch)
	assert.Equal(t, st.VoidAfter, same.VoidAfter)
	assert.NotNil(t, same.Takeover)

	other := loadState(path, "zone-2", "host-b")
	assert.Zero(t, other.HeldEpoch, "another zone holds nothing")
	assert.True(t, other.VoidAfter.IsZero(), "another zone has no void cut")
	assert.Nil(t, other.Takeover)
}
