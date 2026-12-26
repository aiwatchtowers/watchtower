package opencode_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/harness"
	_ "watchtower/internal/harness/claude"
	_ "watchtower/internal/harness/codex"
	"watchtower/internal/harness/opencode"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/planusage"
	"watchtower/internal/providerhealth"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
)

// signedInOpenCode is the registered module with a stand-in CLI that says the
// owner is signed in.
func signedInOpenCode(t *testing.T) harness.Harness {
	t.Helper()
	bin := opencodetest.FakeBinary(t, opencodetest.Script{
		"--version":                            {Stdout: "opencode v2.5.1\n"},
		"auth list --format json --standalone": {Stdout: `[{"id":"anthropic"}]`},
	})
	h, err := harness.Lookup(opencode.ID)
	require.NoError(t, err)
	env := harness.Env{Overrides: map[harness.ID]harness.Override{
		opencode.ID: {Binary: func() (string, error) { return bin, nil }},
	}}
	require.Equal(t, harness.AuthSignedIn, h.Setup().AuthStatus(t.Context(), env))
	return h
}

// OpenCode reports no plan limits: no facet, no plan row, no plan source.
func TestOpenCodeHasNoPlanLimits(t *testing.T) {
	h := signedInOpenCode(t)
	_, has := harness.As[harness.PlanUsage](h)
	assert.False(t, has)
	presenter, ok := harness.As[harness.Presenter](h)
	require.True(t, ok)
	assert.Equal(t, harness.PlanUsageCopy{}, presenter.Presentation().PlanUsage)
	assert.False(t, planusage.HasSource(string(opencode.ID)))
}

// Claude out of quota with OpenCode registered and signed in: the reserve is
// Codex, and without Codex there is none. OpenCode is never tried.
func TestOpenCodeNeverTakesOverClaudeQuota(t *testing.T) {
	signedInOpenCode(t)
	codexOnly := []string{"claude", "codex"}

	for _, tc := range []struct {
		name     string
		reserve  string
		peers    []string
		codexOut bool
		tried    []string
		// failed is the provider whose quota error the caller gets; "" = the
		// call succeeds.
		failed string
	}{
		{name: "codex takes over", reserve: "codex", tried: codexOnly},
		{name: "codex out too", reserve: "codex", codexOut: true, tried: codexOnly, failed: "codex"},
		{name: "codex not in the list", reserve: "codex", peers: []string{"claude", "opencode"}, tried: []string{"claude"}, failed: "claude"},
		{name: "opencode set as the reserve of its own list", reserve: "opencode", peers: []string{"claude", "opencode"}, tried: []string{"claude"}, failed: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := providerrouting.Router{Health: providerhealth.New(t.TempDir(), nil), Allowed: func(string) error { return nil }}
			req := providerrouting.Request{Preferred: "claude", Reserve: tc.reserve, Peers: tc.peers,
				Mode: providerrouting.PreferredReserve, Retry: providerrouting.Isolated, Profile: providers.BatchText}
			var tried []string
			_, err := r.Run(context.Background(), req, func(_ context.Context, a providerrouting.Attempt) (providerrouting.Result, error) {
				tried = append(tried, a.Provider)
				if a.Provider == "claude" || tc.codexOut {
					return providerrouting.Result{}, providers.WithFailure(a.Provider, providers.Quota, errors.New("quota"))
				}
				return providerrouting.Result{Text: "ok"}, nil
			})
			assert.Equal(t, tc.tried, tried)
			if tc.failed == "" {
				assert.NoError(t, err)
				return
			}
			var failure *providers.Failure
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, providers.Quota, failure.Category)
			assert.Equal(t, tc.failed, failure.Provider)
		})
	}

	// The default list takes no other reserve.
	r := providerrouting.Router{Allowed: func(string) error { return nil }}
	_, err := r.Run(context.Background(), providerrouting.Request{Preferred: "claude", Reserve: "opencode",
		Mode: providerrouting.PreferredReserve, Retry: providerrouting.Isolated, Profile: providers.BatchText},
		func(context.Context, providerrouting.Attempt) (providerrouting.Result, error) {
			t.Error("no provider may be called")
			return providerrouting.Result{}, nil
		})
	assert.EqualError(t, err, "fallback requires a Claude/Codex pair")

	// The catalog's reserve, with every provider available.
	all := func(string) bool { return true }
	for _, peers := range [][]string{nil, {"claude", "opencode", "codex"}} {
		cfg := &config.Config{}
		cfg.AI.Fallback.Peers = peers
		cfg.AI.Fallback.Provider = "opencode"
		assert.Equal(t, "codex", providers.CatalogPeer("claude", cfg, all), "%v", peers)
		assert.Empty(t, providers.CatalogPeer("opencode", cfg, all), "%v", peers)
	}
}
