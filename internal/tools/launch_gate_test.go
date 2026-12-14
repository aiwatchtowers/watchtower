package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	_ "watchtower/internal/harness/copilot" // a registered kind whose launch is not built yet
)

// start_session refuses an agent whose launch is not built yet (copilot
// until Task C8), and a child of a parent of that kind starts the default
// agent instead of inheriting it.
func TestStartSessionRefusesNotLaunchableAgent(t *testing.T) {
	require.Error(t, agentkind.Kind("copilot").LaunchError(), "the fixture kind must be registered and not launchable")
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	_, err := proposeIn(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","agent":"copilot","reason":"r"}`)
	require.ErrorContains(t, err, `invalid agent "copilot"`)
	assert.Empty(t, w.args, "nothing started")

	_, err = fx.d.Exec(`UPDATE terminal_sessions SET kind = 'copilot' WHERE id = ?`, caller)
	require.NoError(t, err)
	mustApply(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	require.Len(t, w.args, 1)
	assert.NotContains(t, w.args[0], "--agent", "the default agent, not the parent's")
}
