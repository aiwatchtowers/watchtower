package cmd

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/config"
	"watchtower/internal/harness/agy"
	"watchtower/internal/policy/policytest"
	"watchtower/internal/providers"
)

// startMarkCLI is a CLI that only marks its start in the returned file, then
// runs then.
func startMarkCLI(t *testing.T, name, then string) (bin, mark string) {
	t.Helper()
	dir := t.TempDir()
	bin, mark = filepath.Join(dir, name), filepath.Join(dir, "started")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n: > '"+mark+"'\n"+then+"\n"), 0o700))
	return bin, mark
}

// A Mac where agy cannot have its private folder: a background call fails with
// that reason and starts nothing, neither agy nor another provider, also
// when the owner lists agy as a peer. The configured provider stays.
func TestBackgroundAI_NoSilentFallbackForAgy(t *testing.T) {
	for name, fallback := range map[string]config.AIFallbackConfig{
		"default":       {},
		"agy is a peer": {Enabled: true, Peers: []string{"agy", "claude", "codex"}},
	} {
		t.Run(name, func(t *testing.T) {
			policytest.Set(t, nil)
			aiconsenttest.Use(t, "daemon", nil, true)
			home := t.TempDir()
			t.Setenv("HOME", home)
			// A file where the folders of the private root go.
			require.NoError(t, os.WriteFile(filepath.Join(home, ".local"), nil, 0o600))
			agents, marks := map[string]config.AgentConfig{}, []string{}
			for _, id := range []string{"agy", "claude", "codex"} {
				bin, mark := startMarkCLI(t, id, "exit 1")
				agents[id] = config.AgentConfig{Path: bin}
				marks = append(marks, mark)
			}
			cfg := &config.Config{ActiveWorkspace: "acme", AI: config.AIConfig{Provider: "agy", Fallback: fallback}, Agents: agents,
				ClaudePath: agents["claude"].Path, CodexPath: agents["codex"].Path}

			pooled, closePool := cliPooledGenerator(cfg)
			t.Cleanup(closePool)
			ctx := aiconsent.WithAdmitted(t.Context(), "digests")
			_, _, _, err := pooled.Generate(ctx, "", "user", "")
			require.ErrorIs(t, err, agy.ErrIsolationUnavailable)
			var failure *providers.Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, "agy", failure.Provider)
			assert.Equal(t, providers.Capability, failure.Category)
			assert.Contains(t, err.Error(), "Antigravity can't run background tasks on this Mac")
			assert.NotContains(t, err.Error(), home)
			for _, mark := range marks {
				assert.NoFileExists(t, mark)
			}

			// With the folder agy starts, and its own failure is the end too.
			require.NoError(t, os.Remove(filepath.Join(home, ".local")))
			_, _, _, err = pooled.Generate(ctx, "", "user", "")
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, "agy", failure.Provider)
			assert.FileExists(t, marks[0])
			assert.NoFileExists(t, marks[1])
			assert.NoFileExists(t, marks[2])
			assert.Equal(t, "agy", cfg.AI.Provider)
		})
	}
}

type modelsRow struct {
	ID            string   `json:"id"`
	DefaultLight  string   `json:"default_light"`
	ResolvedLight string   `json:"resolved_light"`
	LiveModels    bool     `json:"live_models"`
	Models        []string `json:"models"`
	Error         string   `json:"error"`
}

// modelsRows are the rows of `ai models --json` with extra appended to the
// config, by provider id.
func modelsRows(t *testing.T, extra string) map[string]modelsRow {
	t.Helper()
	t.Cleanup(setupWatchTestEnv(t))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[{"id":"llama4:8b"}]}`))
	}))
	t.Cleanup(srv.Close)
	pointOllamaAt(t, srv.URL)
	f, err := os.OpenFile(flagConfig, os.O_APPEND|os.O_WRONLY, 0o600)
	require.NoError(t, err)
	_, err = f.WriteString(extra)
	require.NoError(t, err)
	require.NoError(t, f.Close())

	buf := &bytes.Buffer{}
	aiModelsCmd.SetOut(buf)
	oldJSON := aiModelsFlagJSON
	aiModelsFlagJSON = true
	t.Cleanup(func() { aiModelsFlagJSON = oldJSON; aiModelsCmd.SetOut(nil) })
	require.NoError(t, runAIModels(aiModelsCmd, nil))
	var parsed struct{ Providers []modelsRow }
	require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed), buf.String())
	rows := map[string]modelsRow{}
	for _, r := range parsed.Providers {
		rows[r.ID] = r
	}
	require.Len(t, rows, len(providers.All()))
	return rows
}

func assertOtherRowsWhole(t *testing.T, rows map[string]modelsRow) {
	t.Helper()
	assert.Equal(t, []string{"llama4:8b"}, rows["ollama"].Models)
	assert.Equal(t, "haiku", rows["claude"].ResolvedLight)
	for id, r := range rows {
		assert.Empty(t, r.Error, id)
	}
}

// Without the binary the catalog still has agy's row, with no model, and every
// other provider's row is whole.
func TestAIModels_AgyNotInstalled(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	rows := modelsRows(t, "agents:\n  agy:\n    path: "+filepath.Join(t.TempDir(), "agy")+"\n")
	require.Contains(t, rows, "agy")
	assert.Equal(t, modelsRow{ID: "agy"}, rows["agy"])
	assertOtherRowsWhole(t, rows)
}

// The catalog starts no agy, so an `agy models` that hangs or fails holds up
// and breaks no row.
func TestAIModels_AgyModelsFailIsolated(t *testing.T) {
	for name, then := range map[string]string{"hangs": "exec /bin/sleep 20", "fails": "exit 1"} {
		t.Run(name, func(t *testing.T) {
			bin, mark := startMarkCLI(t, "agy", then)
			rows := modelsRows(t, "agents:\n  agy:\n    path: "+bin+"\n")
			assert.NoFileExists(t, mark)
			assert.Equal(t, modelsRow{ID: "agy"}, rows["agy"])
			assertOtherRowsWhole(t, rows)
		})
	}
}
