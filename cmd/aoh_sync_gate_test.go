package cmd

import (
	"crypto/ed25519"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/aoh/peer"
	"watchtower/internal/hub"
)

// aohHubDir is a hub dir holding aoh.json (a finished link when linking is
// "", one still being made otherwise) and a key ring with a workspace key.
func aohHubDir(t *testing.T, linking string) string {
	t.Helper()
	dir := t.TempDir()
	st := link.State{Version: 1, WorkspaceLinkID: "link-1", Role: link.RolePrimary,
		Primary: link.HostKeys{HubID: "hub-mac"}, AOH: link.HostKeys{HubID: "hub-aoh"},
		PrimaryRelayAuthKey: make(ed25519.PublicKey, ed25519.PublicKeySize), Linking: linking}
	buf, err := json.Marshal(st)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), buf, 0o600))
	ks, err := peer.OpenKeyStore(dir)
	require.NoError(t, err)
	_, err = ks.Rotate(t.Context())
	require.NoError(t, err)
	return dir
}

// TestAOHSyncNowRefusedWithoutLease (AOH spec §10): on a host linked to an
// always-on hub that does not hold the writer lease, `sync --now` and a
// one-shot `sync` are refused before any signal or write, naming the
// always-on host; --stop is not. Unlinked (or a link still being made), or
// holding the lease, they behave as before (here: no daemon is running).
func TestAOHSyncNowRefusedWithoutLease(t *testing.T) {
	type flags struct{ now, stop, daemon bool }
	cases := []struct {
		name    string
		hubDir  func(t *testing.T) string
		held    bool
		flags   flags
		refused bool
	}{
		{"linked --now", func(t *testing.T) string { return aohHubDir(t, "") }, false, flags{now: true}, true},
		{"linked one-shot", func(t *testing.T) string { return aohHubDir(t, "") }, false, flags{}, true},
		{"linked --daemon --now", func(t *testing.T) string { return aohHubDir(t, "") }, false, flags{now: true, daemon: true}, true},
		{"unreadable link --now", func(t *testing.T) string {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, link.StateFileName), []byte("{"), 0o600))
			return dir
		}, false, flags{now: true}, true},
		{"linked --stop", func(t *testing.T) string { return aohHubDir(t, "") }, false, flags{stop: true}, false},
		{"linked and held --now", func(t *testing.T) string { return aohHubDir(t, "") }, true, flags{now: true}, false},
		{"unlinked --now", func(t *testing.T) string { return t.TempDir() }, false, flags{now: true}, false},
		{"link pending --now", func(t *testing.T) string { return aohHubDir(t, "zone") }, false, flags{now: true}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(hub.EnvHubDir, tc.hubDir(t))
			cfgFile := filepath.Join(home, "config.yaml")
			require.NoError(t, os.WriteFile(cfgFile, []byte("active_workspace: test-ws\n"), 0o600))
			origCfg, origNow, origStop, origDaemon, origHeld := flagConfig, syncFlagNow, syncFlagStop, syncFlagDaemon, aohHostHoldsLease
			flagConfig, syncFlagNow, syncFlagStop, syncFlagDaemon = cfgFile, tc.flags.now, tc.flags.stop, tc.flags.daemon
			aohHostHoldsLease = func() bool { return tc.held }
			t.Cleanup(func() {
				flagConfig, syncFlagNow, syncFlagStop, syncFlagDaemon, aohHostHoldsLease = origCfg, origNow, origStop, origDaemon, origHeld
			})

			err := runSync(&cobra.Command{}, nil)
			if tc.refused {
				require.ErrorIs(t, err, errAOHWriting)
				assert.Contains(t, err.Error(), "the always-on host is writing now")
				entries, _ := os.ReadDir(home)
				for _, e := range entries {
					assert.Contains(t, []string{"config.yaml"}, e.Name(), "a refused sync wrote %s", e.Name())
				}
				return
			}
			if err != nil {
				assert.NotErrorIs(t, err, errAOHWriting)
			}
			if tc.flags.now {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "no daemon is running", "not refused: the old --now path")
			}
		})
	}
}
