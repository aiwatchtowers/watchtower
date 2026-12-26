package chatstore

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestTurnLockHolder: the holder's name reads back; an empty, missing or
// torn file and a gone process name nobody; a clear empties the file
// (#3014 F-485-1).
func TestTurnLockHolder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "7.lock")
	read := func() string {
		t.Helper()
		id, err := TurnLockHolder(path)
		require.NoError(t, err)
		return id
	}
	assert.Empty(t, read(), "missing file")
	require.NoError(t, ClearTurnLockHolder(path), "a missing file is already clear")

	require.NoError(t, WriteTurnLockHolder(path, "turn-1"))
	assert.Equal(t, "turn-1", read())

	require.NoError(t, ClearTurnLockHolder(path))
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Empty(t, b)
	assert.Empty(t, read(), "cleared")

	for _, torn := range []string{strconv.Itoa(os.Getpid()), "x turn-1", "0 turn-1", strconv.Itoa(os.Getpid()) + " "} {
		require.NoError(t, os.WriteFile(path, []byte(torn), 0o600))
		assert.Empty(t, read(), "torn %q", torn)
	}
	require.NoError(t, os.WriteFile(path, []byte("999999 turn-1"), 0o600))
	assert.Empty(t, read(), "a gone process")
}
