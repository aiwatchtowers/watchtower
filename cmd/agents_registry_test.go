package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/agentsjson"
)

// runAgentsRegistryCmd runs `watchtower agents <args>` with no binary of any module
// found and an empty home, so the live rows are the same on every machine.
func runAgentsRegistryCmd(t *testing.T, cfgBody string, args ...string) (string, error) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	if cfgBody != "" {
		require.NoError(t, os.WriteFile(cfgFile, []byte(cfgBody), 0o600))
	}
	origCfg, origEnv := flagConfig, agentsEnv
	flagConfig = cfgFile
	agentsEnv = func(cfg *config.Config) harness.Env {
		e := harness.Env{Config: cfg, Overrides: map[harness.ID]harness.Override{}}
		for _, h := range harness.All() {
			e.Overrides[h.ID()] = harness.Override{Binary: func() (string, error) { return "", errors.New("none") },
				Home: func() string { return filepath.Join(os.Getenv("HOME"), "none") }}
		}
		return e
	}
	t.Cleanup(func() { flagConfig, agentsEnv, flagAgentsListJSON = origCfg, origEnv, false })
	var out bytes.Buffer
	rootCmd.SetOut(&out)
	rootCmd.SetErr(&bytes.Buffer{})
	rootCmd.SetArgs(append([]string{"agents"}, args...))
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	return out.String(), err
}

// TestAgentsJSONGolden: `agents --json` is the v1 document, byte for byte
// (go test ./cmd -run TestAgentsJSONGolden -update rewrites it).
func TestAgentsJSONGolden(t *testing.T) {
	out, err := runAgentsRegistryCmd(t, "active_workspace: test\n", "--json")
	require.NoError(t, err)
	var pretty bytes.Buffer
	require.NoError(t, json.Indent(&pretty, []byte(out), "", "  "))
	pretty.WriteByte('\n')
	golden := filepath.Join("testdata", "agents_v1.golden.json")
	if *updateSessionReportGolden {
		require.NoError(t, os.WriteFile(golden, pretty.Bytes(), 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err)
	assert.Equal(t, string(want), pretty.String())
}

// The configured defaults win; an unreadable config still answers with the
// defaults, never an empty list (the Desktop falls back only when the CLI
// itself fails).
func TestAgentsJSONDefaults(t *testing.T) {
	out, err := runAgentsRegistryCmd(t, "active_workspace: test\nworkbench:\n  default_agent: codex\nai:\n  provider: codex\n", "--json")
	require.NoError(t, err)
	var d struct {
		V               int    `json:"v"`
		DefaultAgent    string `json:"default_agent"`
		DefaultProvider string `json:"default_provider"`
		PrimaryAgent    string `json:"primary_agent"`
		PrimaryProvider string `json:"primary_provider"`
		Harnesses       []struct {
			ID string `json:"id"`
		} `json:"harnesses"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &d), out)
	assert.Equal(t, 1, d.V)
	assert.Equal(t, "codex", d.DefaultAgent)
	assert.Equal(t, "codex", d.DefaultProvider)
	// The primary agent and provider are the registry's, never the config's.
	assert.Equal(t, string(harness.DefaultID), d.PrimaryAgent)
	assert.Equal(t, config.DefaultAIProvider, d.PrimaryProvider)
	assert.Len(t, d.Harnesses, len(harness.All()))

	out, err = runAgentsRegistryCmd(t, "{not yaml", "--json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(out), &d), out)
	assert.Equal(t, string(harness.DefaultID), d.DefaultAgent)
	assert.Len(t, d.Harnesses, len(harness.All()))
}

// `agents --json` hands the sign-in probes a context that ends with the
// command: a signal.NotifyContext, so a SIGINT/SIGTERM cancels it too (a bare cmd.Context() never ends, and a probe in its own process
// group would outlive the CLI).
func TestAgentsJSONProbeContextEndsWithCommand(t *testing.T) {
	var done <-chan struct{}
	orig := agentsLive
	agentsLive = func(ctx context.Context, e harness.Env) agentsjson.Doc {
		done = ctx.Done()
		require.NoError(t, ctx.Err(), "the probes start on a live context")
		return agentsjson.Static()
	}
	t.Cleanup(func() { agentsLive = orig })
	_, err := runAgentsRegistryCmd(t, "active_workspace: test\n", "--json")
	require.NoError(t, err)
	require.NotNil(t, done, "a context that can never end")
	select {
	case <-done:
	default:
		t.Fatal("the probe context is still live after the command returned")
	}
}

// The plain list shows no sign-in state, so it asks no module for one.
func TestAgentsPlainListRunsNoAuthProbe(t *testing.T) {
	orig := agentsLive
	agentsLive = func(context.Context, harness.Env) agentsjson.Doc {
		t.Error("the plain list read the live document with sign-in states")
		return agentsjson.Static()
	}
	t.Cleanup(func() { agentsLive = orig })
	out, err := runAgentsRegistryCmd(t, "active_workspace: test\n")
	require.NoError(t, err)
	assert.Contains(t, out, "copilot")
}
