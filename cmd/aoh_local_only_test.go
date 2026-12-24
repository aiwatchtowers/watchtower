package cmd

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aoh/host"
	"watchtower/internal/aoh/journal"
	"watchtower/internal/aoh/link"
	"watchtower/internal/hub"
)

const oldHostText = "Your always-on host needs an update. Until then it can send this text to Claude or Codex."

// linkedHost links this host to an always-on one whose last report is peer
// (nil: none yet).
func linkedHost(t *testing.T, peer *journal.HostStatus) {
	t.Helper()
	dir := aohHubDir(t, "")
	t.Setenv(hub.EnvHubDir, dir)
	st, _, err := link.Load(dir)
	require.NoError(t, err)
	w, _, _, _ := statusWriter(t, link.RolePrimary)
	w.dir, w.link = dir, st
	w.afterTick(t.Context(), host.Snapshot{Peer: peer})
}

func TestAOHReportSaysThatItReadsLocalOnly(t *testing.T) {
	w, _, _, _ := statusWriter(t, link.RoleAOH)
	w.afterTick(t.Context(), host.Snapshot{})
	raw, err := json.Marshal(w.reportNow())
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"local_only":true`)
}

// While something is kept on this Mac, an always-on host that does not know the
// setting is named wherever the owner looks at either of them.
func TestAILocal_WarnsAboutAnOlderAlwaysOnHost(t *testing.T) {
	older, current := &journal.HostStatus{Name: "pi", Version: "1.0"}, &journal.HostStatus{Name: "pi", LocalOnly: true}
	for name, tc := range map[string]struct {
		peer  *journal.HostStatus
		ai    string
		warns bool
	}{
		"older, slack ticked": {older, section(true, "slack"), true},
		"older, unreadable":   {older, "  local_only: {enabled: perhaps}\n", true},
		"older, off":          {older, section(false, "slack"), false},
		"older, none ticked":  {older, section(true), false},
		"current":             {current, section(true, "slack"), false},
		"no report yet":       {nil, section(true, "slack"), false},
	} {
		t.Run(name, func(t *testing.T) {
			aiLocalFixture(t, tc.ai)
			linkedHost(t, tc.peer)
			want := ""
			if tc.warns {
				want = oldHostText
			}
			assert.Equal(t, want, aiLocalStatus(t).HostWarning)
			for _, args := range [][]string{{"ai", "local", "status"}, {"aoh", "status"}, {"aoh", "status", "--json"}} {
				out, _, err := runRootCmd(t, append(aiLocalCmds, aohStatusCmd), args...)
				require.NoError(t, err)
				if tc.warns {
					assert.Contains(t, out, oldHostText, "%v", args)
				} else {
					assert.NotContains(t, out, "needs an update", "%v", args)
				}
			}
		})
	}
}

func TestAILocal_NoHostNoWarning(t *testing.T) {
	aiLocalFixture(t, section(true, "slack"))
	t.Setenv(hub.EnvHubDir, t.TempDir())
	assert.Empty(t, aiLocalStatus(t).HostWarning)
}

// Turning it on is not refused: that would leave this Mac unprotected too.
func TestAILocalSet_WarnsAboutAnOlderAlwaysOnHost(t *testing.T) {
	aiLocalFixture(t, section(false, "slack"))
	localOllama(t, "OK")
	linkedHost(t, &journal.HostStatus{Name: "pi", Version: "1.0"})
	got := aiLocalSet(t, "--enabled")
	assert.True(t, got.Saved)
	assert.Equal(t, oldHostText, got.HostWarning)
	assert.True(t, savedLocalOnly(t).Enabled)

	out, err := runAILocal(t, "set", "--add-source", "email")
	require.NoError(t, err)
	assert.Contains(t, out, "Saved.")
	assert.Contains(t, out, oldHostText)

	assert.Empty(t, aiLocalSet(t, "--enabled=false").HostWarning)
}
