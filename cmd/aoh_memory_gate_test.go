package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
)

// TestAOHMemoryWritesRefusedOnAOH: on the always-on host (and on a host
// whose link does not read) the memory commands that write the vault are
// refused before they open the vault (seed's dry run is not: it writes
// nothing); on the primary and unlinked they are not.
func TestAOHMemoryWritesRefusedOnAOH(t *testing.T) {
	asAOH := func(t *testing.T) string {
		dir := aohHubDir(t, "")
		st, _, err := link.Load(dir)
		require.NoError(t, err)
		st.Role = link.RoleAOH
		buf, err := json.Marshal(st)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), buf, 0o600))
		return dir
	}
	broken := func(t *testing.T) string {
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{"), 0o600))
		return dir
	}
	cases := []struct {
		name    string
		hubDir  func(t *testing.T) string
		refused bool
	}{
		{"aoh", asAOH, true},
		{"unreadable link", broken, true},
		{"primary", func(t *testing.T) string { return aohHubDir(t, "") }, false},
		{"unlinked", func(t *testing.T) string { return t.TempDir() }, false},
	}
	cmds := map[string]func(*cobra.Command, []string) error{
		"consolidate":       runMemoryConsolidate,
		"reset-to":          runMemoryResetTo,
		"migrate-slack-ids": runMemoryMigrateSlackIDs,
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			orig := flagConfig
			flagConfig = filepath.Join(home, "missing.yaml") // never the owner's config
			t.Cleanup(func() { flagConfig = orig })
			t.Setenv(hub.EnvHubDir, tc.hubDir(t))
			err := aohMemoryRefusal()
			if !tc.refused {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			for name, run := range cmds {
				err := run(&cobra.Command{}, []string{"HEAD"})
				require.Error(t, err, name)
				assert.Contains(t, err.Error(), "memory is written on the primary", name)
			}
			seed := func(dry bool) error {
				c := &cobra.Command{}
				c.Flags().Bool("dry-run", dry, "")
				return runMemorySeed(c, nil)
			}
			err = seed(false)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "memory is written on the primary", "seed")
			if err := seed(true); err != nil {
				assert.NotContains(t, err.Error(), "memory is written on the primary", "a dry run writes nothing")
			}
		})
	}
}
