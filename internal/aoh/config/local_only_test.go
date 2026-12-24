package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	wtconfig "watchtower/internal/config"
)

const (
	acme       = "active_workspace: acme\n"
	keepsSlack = acme + "ai:\n  local_only:\n    enabled: true\n    model: qwen\n    on_battery: true\n    sources: [slack, email]\n"
	keepsNone  = acme + "ai:\n  local_only:\n    enabled: false\n    model: qwen\n    sources: [slack, email]\n"
	markerFile = ".local-only"
)

// aohKeeps is On This Mac Only as the AOH's guard reads it, in a process that
// has not read it before.
func aohKeeps(t *testing.T, w *world) wtconfig.LocalOnlyConfig {
	t.Helper()
	path := w.aoh.env.ConfigPath
	ai, _, err := wtconfig.ReadLocalOnly(path, wtconfig.LocalOnlyMarked(path))
	require.NoError(t, err)
	return ai.LocalOnly
}

func TestAOHConfigCarriesLocalOnly(t *testing.T) {
	w := newWorld(t)
	restarts := 0
	w.app.Restart = func(string) { restarts++ }
	writeFile(t, w.mac.env.ConfigPath, keepsSlack+"  ollama_url: http://localhost:1\n")
	writeFile(t, w.aoh.env.ConfigPath, acme+"ai:\n  ollama_url: http://localhost:2\n")
	w.sync(t)
	assert.Equal(t, wtconfig.LocalOnlyConfig{Enabled: true, Sources: []string{"slack", "email"}, Model: "qwen"}, aohKeeps(t, w),
		"the power of the Mac says nothing about the AOH's")
	assert.FileExists(t, w.aoh.env.ConfigPath+markerFile)
	assert.Equal(t, 1, restarts)
	cfg, err := wtconfig.Load(w.aoh.env.ConfigPath)
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:2", cfg.AI.OllamaURL, "each host has its own server")

	// Off arrives, and nothing holds the AOH afterwards, not even a file
	// that loses the section.
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	assert.False(t, aohKeeps(t, w).Enabled)
	assert.NoFileExists(t, w.aoh.env.ConfigPath+markerFile)
	writeFile(t, w.aoh.env.ConfigPath, acme)
	assert.False(t, aohKeeps(t, w).Enabled)
}

func TestAOHConfigKeepsItsOwnBatteryChoice(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	writeFile(t, w.aoh.env.ConfigPath, keepsSlack)
	w.sync(t)
	got := aohKeeps(t, w)
	assert.True(t, got.OnBattery)
	assert.False(t, got.Enabled)
}

// Nothing ticked and nothing chosen are values of their own.
func TestAOHConfigCarriesLocalOnlyWithNothingTicked(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, acme+"ai:\n  local_only: {enabled: true, model: qwen, sources: []}\n")
	w.sync(t)
	got := aohKeeps(t, w)
	assert.True(t, got.Enabled)
	assert.Empty(t, got.Sources)
}

// A primary that never used the switch, or whose build does not know it,
// says nothing about it: the AOH keeps what it has.
func TestAOHConfigSilenceDoesNotLowerTheProtection(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, acme+"ai:\n  provider: codex\n")
	writeFile(t, w.aoh.env.ConfigPath, keepsSlack)
	rec, err := Build(t.Context(), w.mac.env, w.pub.AccountKeys)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"ai.provider": "codex"}, rec.Keys, "an older AOH refuses a key it does not know")
	w.sync(t)
	assert.True(t, aohKeeps(t, w).Covers("slack"))
}

// While the primary cannot read its setting it publishes no record: the AOH
// stays as it is, and a new one gets no settings to start with.
func TestAOHConfigDamagedLocalOnlyIsNotPublished(t *testing.T) {
	for name, damaged := range map[string]string{
		"section lost":     acme,
		"no switch":        acme + "ai:\n  local_only: {model: qwen, sources: [slack]}\n",
		"no sources":       acme + "ai:\n  local_only: {enabled: true, model: qwen}\n",
		"not a boolean":    acme + "ai:\n  local_only: {enabled: perhaps, model: qwen, sources: [slack]}\n",
		"written twice":    keepsSlack + "ai.local_only.enabled: false\n",
		"broken elsewhere": keepsSlack + "inbox: [\n",
		"file lost":        "",
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			writeFile(t, w.mac.env.ConfigPath, keepsSlack)
			require.NoError(t, wtconfig.KeepLocalOnlyMarker(w.mac.env.ConfigPath))
			w.sync(t)
			saves := w.saves(t)

			writeFile(t, w.mac.env.ConfigPath, damaged)
			if damaged == "" {
				require.NoError(t, os.Remove(w.mac.env.ConfigPath))
			}
			require.Error(t, w.pub.Tick(t.Context(), w.saved))
			assert.Equal(t, saves, w.saves(t))
			require.NoError(t, w.app.Tick(t.Context(), w.f))
			assert.True(t, aohKeeps(t, w).Covers("slack"))

			writeFile(t, w.mac.env.ConfigPath, keepsNone)
			w.sync(t)
			assert.False(t, aohKeeps(t, w).Enabled, "the repaired setting arrives")
		})
	}
}

// The protection does not wait for the other steps of the apply.
func TestAOHConfigLocalOnlyIsAppliedFirst(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(w.aoh.env.WorkspaceDir, "automations")))
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f), "a linked recipe folder is refused")
	assert.True(t, aohKeeps(t, w).Covers("slack"))
}

// A config.yaml that cannot take the switch holds everything, until it can.
func TestAOHConfigLocalOnlyOverABrokenFile(t *testing.T) {
	w := newWorld(t)
	path := w.aoh.env.ConfigPath
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	writeFile(t, path, "inbox: [\n")
	require.NoError(t, w.pub.Tick(t.Context(), w.saved))
	require.Error(t, w.app.Tick(t.Context(), w.f))
	_, _, err := wtconfig.ReadLocalOnly(path, wtconfig.LocalOnlyMarked(path))
	require.Error(t, err, "held")

	writeFile(t, path, acme)
	w.clock = w.clock.Add(DefaultPartialRetry)
	require.NoError(t, w.app.Tick(t.Context(), w.f))
	assert.True(t, aohKeeps(t, w).Covers("slack"))
	writeFile(t, w.mac.env.ConfigPath, keepsNone)
	w.sync(t)
	assert.False(t, aohKeeps(t, w).Enabled)
	assert.NoFileExists(t, path+markerFile)
}

// An AOH of a build from before the switch refuses the whole record. It has not
// applied one then, so a new link does not start to work.
func TestAOHConfigLocalOnlyIsRefusedByAnOlderBuild(t *testing.T) {
	w := newWorld(t)
	writeFile(t, w.mac.env.ConfigPath, keepsSlack)
	rec, err := Build(t.Context(), w.mac.env, w.pub.AccountKeys)
	require.NoError(t, err)
	_, err = wtconfig.WriteKeys(w.aoh.env.ConfigPath, RecordKeyPaths, rec.Keys) // the older Apply
	require.ErrorContains(t, err, "is not one the record carries")
	assert.NoFileExists(t, w.aoh.env.ConfigPath)
}
