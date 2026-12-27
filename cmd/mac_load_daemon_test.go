package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
)

func TestMacLoadSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	loads := 0
	s := macLoadSwitch{path: path, load: func(p string) (*config.Config, error) {
		loads++
		return config.Load(p)
	}}
	write := func(text string) {
		t.Helper()
		// A new file each time, as every writer of the config saves it.
		tmp := path + ".new"
		require.NoError(t, os.WriteFile(tmp, []byte(text), 0o600))
		require.NoError(t, os.Rename(tmp, path))
	}

	assert.False(t, s.enabled(), "no config file")

	write("mac_load:\n  enabled: true\n")
	assert.True(t, s.enabled())
	assert.True(t, s.enabled())
	assert.Equal(t, 1, loads, "read once for one change")

	write("mac_load: [not, a, switch\n")
	assert.True(t, s.enabled(), "an unreadable config keeps the last value")
	require.NoError(t, os.Remove(path))
	assert.True(t, s.enabled(), "so does a missing one")

	write("mac_load:\n  enabled: false\n")
	assert.False(t, s.enabled())
}
