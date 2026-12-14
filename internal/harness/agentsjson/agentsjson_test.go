package agentsjson

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness"
	_ "watchtower/internal/harness/all"
)

// The bundled agent_capabilities.json (both copies) is what the registry
// generates: `make gen-agents` rewrites it, `make gen-interface-check`
// fails on a stale one.
func TestGenAgentsUpToDate(t *testing.T) {
	root := filepath.Join("..", "..", "..")
	stale, err := Sync(root, false)
	require.NoError(t, err)
	assert.Empty(t, stale, "run make gen-agents")
}

// Sync writes every stale copy, a missing one too, and a second run finds
// nothing to do.
func TestGenAgentsSyncWrites(t *testing.T) {
	root := t.TempDir()
	for _, rel := range CapabilitiesFiles[:1] {
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, rel), []byte("{}"), 0o644))
	}
	require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, CapabilitiesFiles[1])), 0o755))
	stale, err := Sync(root, true)
	require.NoError(t, err)
	assert.Equal(t, CapabilitiesFiles, stale)
	stale, err = Sync(root, false)
	require.NoError(t, err)
	assert.Empty(t, stale)
	// A copy whose folder is missing is an error, never a silent skip.
	_, err = Sync(filepath.Join(root, "nowhere"), true)
	assert.Error(t, err)
}

// Every module with a session carries its session profile, and the one a
// Desktop launches itself carries a recipe; a LaunchViaCLI module has none.
func TestStaticRowsFromModules(t *testing.T) {
	d := Static()
	assert.Equal(t, Version, d.V)
	require.Len(t, d.Harnesses, len(harness.All()))
	for _, r := range d.Harnesses {
		assert.Equal(t, r.Roles.Session, r.Session != nil, r.ID)
		assert.Equal(t, r.Roles.Session, r.Caps.Session != nil, r.ID)
		assert.Equal(t, r.Roles.LLM, r.Caps.LLM != nil, r.ID)
		if r.Caps.LaunchViaCLI {
			assert.Nil(t, r.Launch, r.ID)
		}
		assert.Nil(t, r.Setup.Found, "the bundled rows carry no machine state")
		assert.Nil(t, r.Setup.Auth, r.ID)
		if r.Caps.AssistantConnectors {
			assert.Contains(t, r.ToolClasses, ConnectorCallToolOf(r), r.ID)
		}
	}
}

// Live reports a missing binary as not found and keeps the configured
// default, an unknown one included.
func TestLiveSetupNotFound(t *testing.T) {
	none := func() (string, error) { return "", os.ErrNotExist }
	e := harness.Env{Overrides: map[harness.ID]harness.Override{}}
	for _, h := range harness.All() {
		e.Overrides[h.ID()] = harness.Override{Binary: none, Home: t.TempDir}
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	d := Live(context.Background(), e)
	for _, r := range d.Harnesses {
		if r.Roles.Session {
			require.NotNil(t, r.Setup.Found, r.ID)
			assert.False(t, *r.Setup.Found, r.ID)
			assert.Empty(t, r.Setup.Path, r.ID)
		}
	}
}

// ConnectorCallToolOf is the row's stored connector-call tool name.
func ConnectorCallToolOf(r Row) string {
	for name, class := range r.ToolClasses {
		if class == harness.ToolClassConnectorCall {
			return name
		}
	}
	return ""
}
