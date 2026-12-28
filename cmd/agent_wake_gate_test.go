package cmd

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/sessionline"
)

// A woken Claude session reaches the line gate's admitted state with no
// prompt typed: `claude --resume` fires SessionStart "resume" at process
// start, and the workbench state hooks mark the run, so the gate lets the
// message through and the hooks vouch for its Return. (A Codex run fires
// SessionStart only with its first prompt, so a resumed Codex run with none
// never gets here: agentbus.Wakeable keeps Codex sessions for their next
// run.)
func TestWake_ResumedRunReachesTheLineGate(t *testing.T) {
	database, pid, row := briefSessionFixture(t)
	installBriefStateHooks(t, database, pid)
	t.Setenv(terminalSessionEnv, strconv.FormatInt(row, 10))
	runStarted := time.Now().UTC().Add(-time.Second)

	_, errOut := runBriefHook(t, pid, hookPayload("resume", briefLaunchID))
	require.Empty(t, errOut)

	now := time.Now().UTC()
	s, state, err := sessionline.Load(context.Background(), database, row, runStarted, now)
	require.NoError(t, err)
	hold, _ := sessionline.Gate(state, now)
	assert.Empty(t, hold, "the resumed run is admitted")
	_, canSubmit, _, _ := sessionline.Vouch(state, s, true)
	assert.True(t, canSubmit, "its hooks vouch for the Return")
}
