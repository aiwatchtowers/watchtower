package sessionhost

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionagent"
)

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
	agent, ok := sessionagent.Of("codex")
	require.True(t, ok)
	previous.programStatus = agent.NewProgramStatus()
	previous.programStatus.Observe([]byte("\x1b]7501;state=blocked:app=codex:kind=permission\a"))
	require.Equal(t, new(true), previous.infoLocked().CodexPermissionPrompt)
	previous.reaped = true
	require.Nil(t, previous.infoLocked().CodexPermissionPrompt, "exit even if the TUI failed to emit clear")
	require.Nil(t, next.infoLocked().CodexPermissionPrompt)
}
