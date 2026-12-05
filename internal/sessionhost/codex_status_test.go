package sessionhost

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCodexProgramStatusAcrossReads(t *testing.T) {
	for _, term := range []string{"\x1b\\", "\a"} {
		permission := codexStatusPrefix + "blocked:app=codex:kind=permission" + term
		for i := 0; i <= len(permission); i++ {
			var status codexProgramStatus
			status.observe([]byte(permission[:i]))
			status.observe([]byte(permission[i:]))
			require.Equal(t, new(true), status.permissionPrompt, "split at %d", i)
			snapshot := status.permissionPrompt
			status.observe([]byte(codexStatusPrefix + "working:app=codex" + term))
			require.Equal(t, new(false), status.permissionPrompt)
			require.True(t, *snapshot, "previous List snapshot")
		}
	}
}

func TestCodexProgramStatusFallsBackToHooks(t *testing.T) {
	for _, state := range []string{"idle:app=codex", "done:app=codex", "error:app=codex",
		"blocked:app=codex:kind=question", "blocked:app=codex:kind=auth", "clear"} {
		var status codexProgramStatus
		status.observe([]byte(codexStatusPrefix + "working:app=codex\a" + codexStatusPrefix + state + "\a"))
		require.Nil(t, status.permissionPrompt, state)
	}
}

func TestCodexProgramStatusIncompleteAndForeign(t *testing.T) {
	var status codexProgramStatus
	status.observe([]byte("state=working:app=codex\a" + codexStatusPrefix + "working:app=other\a"))
	status.observe([]byte(codexStatusPrefix + strings.Repeat("x", 4096)))
	require.Empty(t, status.pending)
	status.observe([]byte(codexStatusPrefix + "working:app=codex"))
	require.Nil(t, status.permissionPrompt, "a partial status cannot change the display")
	status.observe([]byte(codexStatusPrefix + "blocked:app=codex:kind=permission\x1b\\"))
	require.Equal(t, new(true), status.permissionPrompt, "new escape cancelled the incomplete frame")
}

func TestServerListsOnlyHostedCodexPermissionPrompt(t *testing.T) {
	for _, agent := range []string{"codex", "claude", ""} {
		t.Run(agent, func(t *testing.T) {
			path := startServer(t, Options{})
			c := dial(t, path)
			info := c.launchAgent(1, agent, `printf '\033]7501;state=blocked:app=codex:kind=permission\033\\READY'; read -r line`)
			c.outputUntil(func(s string) bool { return strings.Contains(s, "READY") })
			got := dial(t, path).list()
			require.Len(t, got, 1)
			require.Equal(t, info.Run, got[0].Run)
			if agent == "codex" {
				require.Equal(t, new(true), got[0].CodexPermissionPrompt)
			} else {
				require.Nil(t, got[0].CodexPermissionPrompt)
			}
		})
	}
}

func TestCodexProgramStatusFreshRun(t *testing.T) {
	var previous, next session
	previous.codexStatus.observe([]byte(codexStatusPrefix + "blocked:app=codex:kind=permission\a"))
	require.Equal(t, new(true), previous.infoLocked().CodexPermissionPrompt)
	previous.reaped = true
	require.Nil(t, previous.infoLocked().CodexPermissionPrompt, "exit even if the TUI failed to emit clear")
	require.Nil(t, next.infoLocked().CodexPermissionPrompt)
}
