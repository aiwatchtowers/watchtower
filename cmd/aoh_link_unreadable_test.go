package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
)

// TestAOHUnreadableLinkFailsClosed: a hub dir whose aoh.json cannot be read
// refuses the CLI's writes and leaves the dry run's lease not held, even
// with a held file that says held (written before the link went bad); the
// refusal names the unreadable file.
func TestAOHUnreadableLinkFailsClosed(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{"), 0o600))
	t.Setenv(hub.EnvHubDir, dir)
	origHolds, origRead := aohHostHoldsLease, aohReadHeldEpoch
	t.Cleanup(func() { aohHostHoldsLease, aohReadHeldEpoch = origHolds, origRead })
	aohHostHoldsLease = func() bool { return true }
	aohReadHeldEpoch = func(string, string) (bool, uint64) { return true, 4 }

	err := aohWriterRefusal()
	require.ErrorIs(t, err, errAOHWriting)
	assert.Contains(t, err.Error(), "link cannot be read")
	assert.Contains(t, err.Error(), link.StateFileName)

	l := aohCLILeaseProbe(false)()
	assert.False(t, l.Held, "lease %+v, want not held", l)
	assert.Zero(t, l.Epoch)

	// A readable link with the lease held still writes.
	t.Setenv(hub.EnvHubDir, aohHubDir(t, ""))
	require.NoError(t, aohWriterRefusal())
	assert.True(t, aohCLILeaseProbe(false)().Held)
}
