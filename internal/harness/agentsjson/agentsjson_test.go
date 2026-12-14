package agentsjson

import (
	"context"
	"encoding/json"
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

// noBinaries is an Env in which no real module finds its binary or home
// (an empty PATH and HOME too), so Live never runs a CLI installed on the
// machine (copilot's sign-in probe would reach the network with a real
// token). A test module that ignores the Env still answers.
func noBinaries(t *testing.T) harness.Env {
	t.Helper()
	none := func() (string, error) { return "", os.ErrNotExist }
	e := harness.Env{Overrides: map[harness.ID]harness.Override{}}
	for _, h := range harness.All() {
		e.Overrides[h.ID()] = harness.Override{Binary: none, Home: t.TempDir}
	}
	t.Setenv("PATH", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	return e
}

// Live reports a missing binary as not found and keeps the configured
// default, an unknown one included.
func TestLiveSetupNotFound(t *testing.T) {
	e := noBinaries(t)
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

// setupProbe is a module whose Setup counts the binary lookups it gets.
type setupProbe struct{ lookups *int }

func (setupProbe) ID() harness.ID { return "setup-probe" }
func (setupProbe) Info() harness.Info {
	return harness.Info{Label: "setup-probe", DisplayName: "Setup probe"}
}
func (p setupProbe) Setup() harness.Setup { return p }
func (setupProbe) Caps() harness.Caps     { return harness.Caps{} }
func (p setupProbe) Binary(harness.Env) (string, string) {
	*p.lookups++
	return "/opt/example/bin/probe-cli", "probe-cli"
}
func (setupProbe) InstallRecipe() harness.Install { return harness.Install{NPM: "@example/probe-cli"} }
func (setupProbe) LoginArgv() []string            { return []string{"probe-cli", "login"} }
func (setupProbe) AuthStatus(context.Context, harness.Env) harness.AuthState {
	return harness.AuthSignedIn
}

func probeRow(t *testing.T, d Doc) map[string]any {
	t.Helper()
	b, err := Marshal(d)
	require.NoError(t, err)
	var doc struct {
		Harnesses []map[string]any `json:"harnesses"`
	}
	require.NoError(t, json.Unmarshal(b, &doc))
	for _, r := range doc.Harnesses {
		if r["id"] == "setup-probe" {
			return r["setup"].(map[string]any)
		}
	}
	t.Fatal("no setup-probe row")
	return nil
}

// The static rows are module metadata only: no binary lookup on this host,
// the sign-in argv as the module declares it (command name first).
func TestStaticRowsLookUpNoBinary(t *testing.T) {
	lookups := 0
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups}))
	setup := probeRow(t, Static())
	assert.Zero(t, lookups, "the bundled document must not depend on the host")
	assert.Equal(t, map[string]any{"argv": []any{"probe-cli", "login"}}, setup["login"])
}

// The setup block has the spec's shape ("Data to Swift"): install ways as
// brew_cask/npm/native with null for a way the module does not offer; the
// version is null (nothing probes it); the live document adds found, path
// and auth {state, detail} (detail null: no module reports one), the static
// one carries none of them.
func TestSetupShapeMatchesSpec(t *testing.T) {
	lookups := 0
	t.Cleanup(harness.RegisterTemporary(setupProbe{lookups: &lookups}))
	static := probeRow(t, Static())
	assert.Equal(t, map[string]any{"brew_cask": nil, "npm": "@example/probe-cli", "native": nil}, static["install"])
	assert.Contains(t, static, "version")
	assert.Nil(t, static["version"])
	for _, k := range []string{"found", "path", "auth"} {
		assert.NotContains(t, static, k)
	}
	live := probeRow(t, Live(context.Background(), noBinaries(t)))
	assert.Equal(t, true, live["found"])
	assert.Equal(t, "/opt/example/bin/probe-cli", live["path"])
	assert.Contains(t, live, "version")
	assert.Nil(t, live["version"])
	assert.Equal(t, map[string]any{"state": "signed_in", "detail": nil}, live["auth"])
	assert.Equal(t, 1, lookups, "the live document looks the binary up once, for its status")
}

// LivePaths finds the binaries as Live does but asks no module for its
// sign-in state: the plain `agents` list shows none, so no probe runs.
func TestLivePathsRunsNoAuthProbe(t *testing.T) {
	lookups := 0
	t.Cleanup(harness.RegisterTemporary(noAuthProbe{setupProbe{lookups: &lookups}}))
	d := LivePaths(noBinaries(t))
	var row *Row
	for i := range d.Harnesses {
		if d.Harnesses[i].ID == "setup-probe" {
			row = &d.Harnesses[i]
		}
		assert.Nil(t, d.Harnesses[i].Setup.Auth, d.Harnesses[i].ID)
	}
	require.NotNil(t, row)
	require.NotNil(t, row.Setup.Found)
	assert.True(t, *row.Setup.Found)
	assert.Equal(t, "/opt/example/bin/probe-cli", row.Setup.Path)
	assert.Equal(t, 1, lookups)
}

// noAuthProbe is setupProbe that panics when asked for its sign-in state.
type noAuthProbe struct{ setupProbe }

func (p noAuthProbe) Setup() harness.Setup { return p }
func (noAuthProbe) AuthStatus(context.Context, harness.Env) harness.AuthState {
	panic("LivePaths asked for the sign-in state")
}
