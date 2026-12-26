package agy

import (
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	"watchtower/internal/harness/llmclient"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
	"watchtower/internal/terminal"
)

func has[T any](h harness.Harness) bool { _, ok := harness.As[T](h); return ok }

// The module's names and capabilities, and no facet it does not serve yet.
func TestAgyModuleInfo(t *testing.T) {
	h, err := harness.Lookup("agy")
	require.NoError(t, err)
	info := h.Info()
	assert.Equal(t, "agy", info.Label)
	assert.Equal(t, "Antigravity", info.DisplayName)
	assert.Equal(t, "Antigravity CLI", info.ProductName)
	assert.Equal(t, "agy", info.WireAgent)

	c := h.Caps()
	assert.False(t, c.Quota)
	assert.False(t, c.AssistantConnectors)
	assert.False(t, c.LaunchViaCLI)
	assert.Equal(t, llmCaps, c.LLM)
	assert.Equal(t, caps.ToolsWatchtower, c.LLM.Tools)
	assert.Empty(t, c.LLM.ReservePeer, "nothing falls back to or from agy silently")
	assert.False(t, c.Session.AppSessionID, "agy makes its own conversation id")
	assert.False(t, c.Session.PermissionWait)
	assert.False(t, c.Session.LaunchHooks)
	assert.False(t, c.Session.Analytics)
	assert.NotNil(t, c.Session.StateEvents, "the registry JSON carries a list, never null")
	assert.Equal(t, harness.PhoneCaps{}, c.Session.Phone())

	assert.True(t, has[harness.SessionAgent](h))
	assert.True(t, has[harness.LLM](h))
	assert.True(t, has[harness.ProviderRow](h))
	assert.True(t, has[llmclient.Builder](h))
	assert.False(t, has[harness.Feed](h))
	assert.True(t, has[harness.PlanUsage](h))
	a, ok := harness.As[harness.Analytics](h)
	require.True(t, ok, "every session agent has a row in the report's rules")
	assert.Empty(t, a.AnalyticsRoots(harness.Env{}))
	assert.Equal(t, harness.AnalyticsReport{}, a.AnalyticsReport())
	assert.False(t, has[harness.Launcher](h))
	assert.False(t, has[harness.CLILauncher](h))
}

// No start of agy is offered, and one that gets through never runs a bare
// agy: it ends 127, its prompt kept for the refusal.
func TestAgyLaunchPending(t *testing.T) {
	p, ok := harness.As[harness.LaunchPending](New())
	require.True(t, ok)
	assert.NotEmpty(t, p.LaunchPending())
	prompt := "hello"
	cmd := adapter{}.LaunchCommand(sessionagent.Start{Prompt: &prompt})
	assert.Equal(t, "exit 127", cmd.Command)
	assert.False(t, cmd.Runs)
	assert.Equal(t, &prompt, cmd.Prompt)
	assert.Nil(t, adapter{}.LaunchCommand(sessionagent.Start{Prompt: &prompt, Resume: true}).Prompt)
}

// What later tasks bring answers "nothing here", never a made-up state.
func TestAgyAdapterAnswersNothingYet(t *testing.T) {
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
	assert.ErrorIs(t, err, io.EOF)
	_, err = a.Normalize([]byte("not json"))
	assert.Error(t, err)
}

// The sign-in help line the Desktop looks for is the captured one.
func TestAgyLoginHelpMatchesCapture(t *testing.T) {
	b, err := os.ReadFile("testdata/l0/help_subcommands.txt")
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(b), module{}.Presentation().Setup.LoginHelp.Text))
}
