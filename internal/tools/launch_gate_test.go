package tools

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/harness/harnesstest"
)

// start_session refuses an agent whose launch is not built yet (a
// fake one), and a child of a parent of that kind starts the default
// agent instead of inheriting it.
func TestStartSessionRefusesNotLaunchableAgent(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	require.Error(t, agentkind.Kind(pending).LaunchError(), "the fixture kind must be registered and not launchable")
	fx := newWorkbenchFixture(t)
	addBenchFolder(t, fx.d, fx.a, "hub")
	caller := childOf(t, fx.d, fx.a, 0)
	w := newStartWorld()
	reg := startRegistry(t, fx.d, caller, w.deps())

	_, err := proposeIn(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","agent":"`+pending+`","reason":"r"}`)
	require.ErrorContains(t, err, `invalid agent "`+pending+`"`)
	assert.Empty(t, w.args, "nothing started")

	_, err = fx.d.Exec(`UPDATE terminal_sessions SET kind = ? WHERE id = ?`, pending, caller)
	require.NoError(t, err)
	mustApply(t, reg, fx.a, "start_session", `{"folder":"hub","brief":"b","reason":"r"}`)
	require.Len(t, w.args, 1)
	assert.NotContains(t, w.args[0], "--agent", "the default agent, not the parent's")
}

// The agent argument's schema text does not offer an agent whose launch is
// not built yet.
func TestStartSessionSchemaOmitsNotLaunchableAgent(t *testing.T) {
	pending := harnesstest.RegisterLaunchPending(t)
	require.Contains(t, agentkind.Choices("or"), pending, "the fixture kind must be registered")
	got := NewStartSession(nil, SessionDeps{}).InputSchema.Properties["agent"].Description
	assert.Contains(t, got, "claude, codex")
	assert.NotContains(t, got, pending)
}
