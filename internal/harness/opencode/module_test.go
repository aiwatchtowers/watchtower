package opencode

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
)

func has[T any](h harness.Harness) bool { _, ok := harness.As[T](h); return ok }

// Every name and capability the plan fixes for the module, and no facet it
// does not serve yet.
func TestOpenCodeModuleInfo(t *testing.T) {
	h, err := harness.Lookup("opencode")
	require.NoError(t, err)
	assert.Equal(t, harness.ID("opencode"), h.ID())
	info := h.Info()
	assert.Equal(t, "opencode", info.Label)
	assert.Equal(t, "OpenCode", info.DisplayName)
	assert.Equal(t, "OpenCode", info.ProductName)
	assert.Equal(t, "OpenCode", info.Tag)
	assert.Equal(t, "opencode", info.WireAgent)
	assert.Equal(t, "https://opencode.ai/docs/", info.DocsURL)
	assert.NotEmpty(t, info.Icon)
	assert.NotEmpty(t, info.Tint)

	c := h.Caps()
	assert.False(t, c.Quota)
	assert.False(t, c.AssistantConnectors)
	assert.False(t, c.LaunchViaCLI, "S2 brings the launch")
	assert.Equal(t, caps.Capabilities{}, c.LLM, "L1 and L2 bring the transport")
	assert.True(t, c.Session.AppSessionID)
	assert.False(t, c.Session.PermissionWait, "P4")
	assert.False(t, c.Session.LaunchHooks, "Codex's launch-args path reads it")
	assert.False(t, c.Session.Analytics, "A1 flips it")
	assert.NotNil(t, c.Session.StateEvents, "the registry JSON carries a list, never null")
	assert.Equal(t, harness.PhoneCaps{}, c.Session.Phone())

	assert.True(t, has[harness.SessionAgent](h))
	assert.False(t, has[harness.LLM](h))
	assert.False(t, has[harness.Feed](h))
	assert.False(t, has[harness.PlanUsage](h))
	assert.False(t, has[harness.Analytics](h))
	assert.False(t, has[harness.Launcher](h))
	assert.False(t, has[harness.CLILauncher](h))
}

// Until S2 brings the launch, a start never runs a bare `opencode`: it ends
// 127, the not-found path, and its prompt is still carried for the refusal.
func TestOpenCodeLaunchRefused(t *testing.T) {
	prompt := "hello"
	cmd := adapter{}.LaunchCommand(sessionagent.Start{SessionID: "7d3c1e8a-0000-4000-8000-000000000001", Prompt: &prompt})
	assert.Equal(t, "exit 127", cmd.Command)
	assert.False(t, cmd.Runs)
	assert.Equal(t, &prompt, cmd.Prompt)
	assert.Nil(t, adapter{}.LaunchCommand(sessionagent.Start{Prompt: &prompt, Resume: true}).Prompt, "a resume takes no prompt")
	assert.Equal(t, "agent_not_found", adapter{}.NotFoundReason())
}

// What later tasks bring answers "nothing here", never a made-up state.
func TestOpenCodeAdapterAnswersNothingYet(t *testing.T) {
	a := adapter{}
	_, err := a.Transcript(sessionagent.Row{}).OwnerText(100)
	assert.ErrorIs(t, err, terminal.ErrNoTranscript)
	_, ok := a.Transcript(sessionagent.Row{}).ImportFile()
	assert.False(t, ok)
	outcome, _, err := a.Probe(sessionagent.Row{}, nil, time.Time{})
	require.NoError(t, err)
	assert.Equal(t, sessionagent.ProbeUnknown, outcome)
	_, pulls := a.Watch()
	assert.False(t, pulls)
	_, err = a.Normalize(nil)
	assert.True(t, errors.Is(err, io.EOF))
	_, err = a.Normalize([]byte("not json"))
	assert.Error(t, err)
}
