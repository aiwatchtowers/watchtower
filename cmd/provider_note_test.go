package cmd

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/aiconsent"
	"watchtower/internal/aiconsent/aiconsenttest"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/policy"
	"watchtower/internal/policy/policytest"
)

// The check decides by the provider noted last, so every way to a provider has
// to name it first, and a refusal must stop the text.
func TestEveryLeaf_NotesTheProviderBeforeTheCheck(t *testing.T) {
	pooled := func(t *testing.T, cfg *config.Config) digest.Generator {
		gen, cleanup := cliPooledGenerator(cfg)
		t.Cleanup(cleanup)
		return gen
	}
	plain := func(build func(*config.Config) digest.Generator) func(*testing.T, *config.Config) digest.Generator {
		return func(_ *testing.T, cfg *config.Config) digest.Generator { return build(cfg) }
	}
	for name, tc := range map[string]struct {
		build  func(*testing.T, *config.Config) digest.Generator
		routed bool
		quota  bool // claude gets the text and has no quota left
		want   []string
	}{
		"routed":                  {build: plain(cliGenerator), routed: true, want: []string{"claude"}},
		"routed, pooled":          {build: pooled, routed: true, want: []string{"claude"}},
		"reserve":                 {build: plain(cliGenerator), routed: true, quota: true, want: []string{"claude", "codex"}},
		"reserve, pooled":         {build: pooled, routed: true, quota: true, want: []string{"claude", "codex"}},
		"pooled":                  {build: pooled, want: []string{"claude"}},
		"bounded":                 {build: plain(cliBoundedGenerator), want: []string{"claude"}},
		"one-off":                 {build: plain(cliGenerator), want: []string{"claude"}},
		"workbench_askguard_stop": {build: plain(askGuardGeneratorFactory), want: []string{"claude"}},
	} {
		t.Run(name, func(t *testing.T) {
			policytest.Set(t, nil)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CODEX_HOME", t.TempDir())
			oldProvider, oldModel := flagProvider, aiFlagModel
			t.Cleanup(func() { flagProvider, aiFlagModel = oldProvider, oldModel })
			flagProvider, aiFlagModel = "", ""
			bin, marker := writeMarkerStub(t)
			cfg := &config.Config{ClaudePath: bin, CodexPath: bin, ActiveWorkspace: "test"}
			cfg.AI.Provider, cfg.AI.ConfiguredProvider = "claude", "claude"
			cfg.AI.Fallback = config.AIFallbackConfig{Enabled: tc.routed, Provider: "codex"}
			if tc.quota {
				cfg.ClaudePath = routingCLI(t, "claude", true)
			}

			var noted []string
			refused := errors.New("refused")
			ctx := digest.WithProviderNote(digest.WithSource(context.Background(), "digest.daily"),
				func(provider string) { noted = append(noted, provider) })
			ctx = digest.WithSendCheck(ctx, func() error {
				// The guard's own check comes before any provider is known.
				if len(noted) > 0 && noted[len(noted)-1] == tc.want[len(tc.want)-1] {
					return refused
				}
				return nil
			})
			_, _, _, err := tc.build(t, cfg).Generate(ctx, "", "request", "")

			require.ErrorIs(t, err, refused)
			assert.Equal(t, tc.want, noted)
			_, statErr := os.Stat(marker)
			assert.ErrorIs(t, statErr, os.ErrNotExist, "the stub got a call")
		})
	}
}

// Consent and policy come first: a provider that may not be called is not named.
func TestLeaf_ForbiddenProviderIsNotNoted(t *testing.T) {
	claudeOnly(t)
	ctx := digest.WithProviderNote(context.Background(), func(provider string) { t.Errorf("noted %s", provider) })
	inner := &countingGenerator{}
	_, _, _, err := policyCheckedGenerator{inner: inner, provider: "codex"}.Generate(ctx, "", "", "")
	require.ErrorIs(t, err, policy.ErrNotAllowed)

	aiconsenttest.Use(t, "cli", backgroundEnv, false)
	_, _, _, err = policyCheckedGenerator{inner: inner, provider: "claude"}.Generate(ctx, "", "", "")
	require.ErrorIs(t, err, aiconsent.ErrPaused)
	assert.Zero(t, inner.calls)
}

// The one-off leaf offers images exactly when its provider takes them.
func TestLegacyCLIGenerator_KeepsTheImageCapability(t *testing.T) {
	policytest.Set(t, nil)
	for provider, want := range map[string]bool{"claude": true, "ollama": false} {
		cfg := &config.Config{AI: config.AIConfig{Provider: provider}}
		_, ok := digest.ImageCapable(legacyCLIGenerator(cfg))
		assert.Equal(t, want, ok, provider)
	}
}
