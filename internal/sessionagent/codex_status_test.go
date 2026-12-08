package sessionagent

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
			status.Observe([]byte(permission[:i]))
			status.Observe([]byte(permission[i:]))
			require.Equal(t, new(true), status.permissionPrompt, "split at %d", i)
			snapshot := status.permissionPrompt
			status.Observe([]byte(codexStatusPrefix + "working:app=codex" + term))
			require.Equal(t, new(false), status.permissionPrompt)
			require.True(t, *snapshot, "previous List snapshot")
		}
	}
}

func TestCodexProgramStatusFallsBackToHooks(t *testing.T) {
	for _, state := range []string{"idle:app=codex", "done:app=codex", "error:app=codex",
		"blocked:app=codex:kind=question", "blocked:app=codex:kind=auth", "clear"} {
		var status codexProgramStatus
		status.Observe([]byte(codexStatusPrefix + "working:app=codex\a" + codexStatusPrefix + state + "\a"))
		require.Nil(t, status.permissionPrompt, state)
	}
}

func TestCodexProgramStatusIncompleteAndForeign(t *testing.T) {
	var status codexProgramStatus
	status.Observe([]byte("state=working:app=codex\a" + codexStatusPrefix + "working:app=other\a"))
	status.Observe([]byte(codexStatusPrefix + strings.Repeat("x", 4096)))
	require.Empty(t, status.pending)
	status.Observe([]byte(codexStatusPrefix + "working:app=codex"))
	require.Nil(t, status.permissionPrompt, "a partial status cannot change the display")
	status.Observe([]byte(codexStatusPrefix + "blocked:app=codex:kind=permission\x1b\\"))
	require.Equal(t, new(true), status.permissionPrompt, "new escape cancelled the incomplete frame")
}

func TestCodexProgramStatusKeepsAcknowledgedErrorUntilNewWork(t *testing.T) {
	var status codexProgramStatus
	status.Observe([]byte(codexStatusPrefix + "error:app=codex\a" + codexStatusPrefix + "idle:app=codex\a"))
	require.True(t, status.ReportedError())
	status.Observe([]byte(codexStatusPrefix + "blocked:app=codex:kind=permission\a"))
	require.False(t, status.ReportedError())
	require.Equal(t, new(true), status.PermissionPrompt())
}
