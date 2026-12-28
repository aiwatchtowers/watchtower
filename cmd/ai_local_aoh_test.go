package cmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/link"
	"watchtower/internal/config"
	"watchtower/internal/hub"
)

const changeItOnYourMac = "This computer is your always-on host. Change this setting on your Mac."

// onAlwaysOnHost links this host as the always-on one and returns its link
// file.
func onAlwaysOnHost(t *testing.T) string {
	t.Helper()
	dir := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, dir)
	path := filepath.Join(dir, link.StateFileName)
	buf, err := os.ReadFile(path)
	require.NoError(t, err)
	mac, aoh := `"role":"`+link.RolePrimary+`"`, `"role":"`+link.RoleAOH+`"`
	require.Contains(t, string(buf), mac)
	require.NoError(t, os.WriteFile(path, []byte(strings.Replace(string(buf), mac, aoh, 1)), 0o600))
	return path
}

// The Mac's setting would take such a change back within a tick.
func TestAILocalSet_OnTheAlwaysOnHostIsRefused(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	localOllama(t, "OK")
	onAlwaysOnHost(t)
	before := configText(t)
	for _, args := range [][]string{{"--enabled=true"}, {"--enabled=false"}, {"--add-source", "email"}, {"--remove-source", "slack"},
		{"--model", "qwen"}, {"--on-battery=true", "--enabled=true"}, {"--server", "http://localhost:1", "--add-source", "email"},
		{"--json", "--enabled=true"}, {"--when-unavailable", "cloud"}, {"--when-unavailable", "wait"}} {
		out, err := runAILocal(t, append([]string{"set"}, args...)...)
		require.EqualError(t, err, changeItOnYourMac, "%v", args)
		assert.NotContains(t, out, "aved", "%v", args)
		assert.Equal(t, before, configText(t), "%v", args)
		assert.NoFileExists(t, flagConfig+".local-only", "%v", args)
	}
}

func TestAILocalSet_OnTheAlwaysOnHostKeepsItsOwnPowerAndServer(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	onAlwaysOnHost(t)
	require.True(t, aiLocalSet(t, "--on-battery=true").Saved)
	require.True(t, aiLocalSet(t, "--server", "http://localhost:1").Saved)
	assert.Equal(t, config.LocalOnlyConfig{OnBattery: true, Model: "qwen", Sources: []string{"slack"}}, savedLocalOnly(t))
	assert.Contains(t, configText(t), "http://localhost:1")
}

// While the setting is held, --enabled=true would not help here either.
func TestAILocalSet_OnTheAlwaysOnHostNamesTheMacWhenHeld(t *testing.T) {
	aiLocalFixture(t, "  local_only: {model: qwen, sources: [slack]}\n")
	require.NoError(t, os.WriteFile(flagConfig+".local-only", nil, 0o600))
	onAlwaysOnHost(t)
	_, err := runAILocal(t, "set", "--on-battery=true")
	require.EqualError(t, err, changeItOnYourMac)
}

func TestAILocalSet_WorksWhenThisIsNoAlwaysOnHost(t *testing.T) {
	for name, change := range map[string]func(t *testing.T, linkFile string){
		"unlinked":      func(t *testing.T, f string) { require.NoError(t, os.Remove(f)) },
		"link not read": func(t *testing.T, f string) { require.NoError(t, os.WriteFile(f, []byte("{"), 0o600)) },
		"the Mac's own": func(t *testing.T, _ string) { t.Setenv(hub.EnvHubDir, aohHubDir(t, "")) },
		"never linked":  func(t *testing.T, _ string) { t.Setenv(hub.EnvHubDir, t.TempDir()) },
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, section(false, "slack"))
			localOllama(t, "OK")
			change(t, onAlwaysOnHost(t))
			require.True(t, aiLocalSet(t, "--enabled=true", "--add-source", "email").Saved)
			assert.True(t, savedLocalOnly(t).Covers("email"))
		})
	}
}
