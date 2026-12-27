package automations_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/automations"
	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	_ "watchtower/internal/harness/ollama" // the server localserver.Registered finds
	"watchtower/internal/llmusage"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
)

// genFunc is a generator made of one function.
type genFunc func(ctx context.Context) (string, *digest.Usage, error)

func (f genFunc) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	text, usage, err := f(ctx)
	return text, usage, "", err
}

// tickedRun runs a script's llm() with a 20,000-byte prompt behind the guard of
// On This Mac Only. Every source is ticked before the call gets to the leaf
// named by tickAt, whose last question it then fails; the model on this Mac
// answers for 70 and 3 tokens. sent is the leaf's own answer to a prompt it got.
func tickedRun(t *testing.T, reserveOn bool, tickAt string, sent genFunc) llmusage.Tokens {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	cfg := &config.Config{ActiveWorkspace: "acme"}
	cfg.AI.Provider = "claude"
	cfg.AI.LocalOnly.Model = "local-model"
	require.NoError(t, os.MkdirAll(cfg.WorkspaceDir(), 0o700))
	if reserveOn {
		cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
	}
	setting := cfg.AI
	settings := func() (config.AIConfig, error) { return setting, nil }
	leaf := func(provider string) digest.Generator {
		return genFunc(func(ctx context.Context) (string, *digest.Usage, error) {
			if provider == tickAt {
				setting.LocalOnly.Enabled = true
				setting.LocalOnly.Sources = []string{config.LocalOnlySlack, config.LocalOnlyEmail, config.LocalOnlyMeetings}
			}
			if err := localonly.CheckLeaving(ctx, settings, false); err != nil {
				return "", nil, err
			}
			return sent(ctx)
		})
	}
	gen := localonly.Wrap(cfg, providerrouting.WrapGenerator(cfg, leaf("claude"), leaf,
		providerrouting.GeneratorOptions{Router: &providerrouting.Router{Allowed: func(string) error { return nil }}}),
		localonly.Deps{
			Settings: settings, Schema: func(string) *jsonschema.Schema { return nil },
			Consent: func(context.Context) error { return nil }, Allowed: func() error { return nil },
			OnBattery:      func() (bool, error) { return false, nil },
			CheckLocal:     onThisMac,
			CheckOnThisMac: onThisMac,
			NewLocal: func(string, string) digest.Generator {
				return genFunc(func(context.Context) (string, *digest.Usage, error) {
					return "local", &digest.Usage{Tokens: llmusage.Tokens{Input: 70, Output: 3}}, nil
				})
			},
			Logf: t.Logf,
		})
	r := mustReturn(t, `try { return llm("`+strings.Repeat("x", 20_000)+`") } catch (e) { return "failed" }`,
		sdkCase{perms: []string{"llm:light"}, backends: &automations.Backends{Generator: gen}}, map[bool]string{true: "local", false: "failed"}[tickAt != ""])
	total := r.env.Journal.Totals()
	assert.Equal(t, 50_000-total.InputTokens-total.OutputTokens, int64(r.env.Meter.Remaining().Tokens), "the budget and the step agree")
	return llmusage.Tokens{Input: total.InputTokens, Output: total.OutputTokens, Estimated: total.Estimated}
}

func onThisMac(context.Context, string, string) (localserver.State, error) {
	return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
}

// A prompt the guard stopped at the last moment was sent to nobody: the run pays
// for the local reply alone.
func TestLLM_PromptTickedWhileQueuedCostsTheLocalReplyOnly(t *testing.T) {
	never := func(context.Context) (string, *digest.Usage, error) {
		return "", nil, errors.New("the prompt was sent")
	}
	for name, reserveOn := range map[string]bool{"reserve on": true, "reserve off": false} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, llmusage.Tokens{Input: 70, Output: 3}, tickedRun(t, reserveOn, "claude", never))
		})
	}
}

// The first provider got the prompt and ran out of quota: that attempt is paid
// for, and the local reply after it too.
func TestLLM_AttemptBeforeTheTickIsCharged(t *testing.T) {
	got := tickedRun(t, true, "codex", func(ctx context.Context) (string, *digest.Usage, error) {
		p, _ := routedLeaves(false)
		text, usage, _, err := p.Generate(ctx, "", "", "")
		return text, usage, err
	})
	assert.Equal(t, llmusage.Tokens{Input: 200 + 70, Output: 5 + 3}, got)
}

func TestLLM_AttemptThatWasSentAndFailedIsCharged(t *testing.T) {
	for name, reserveOn := range map[string]bool{"reserve on": true, "reserve off": false} {
		t.Run(name, func(t *testing.T) {
			got := tickedRun(t, reserveOn, "", func(context.Context) (string, *digest.Usage, error) {
				return "", nil, errors.New("connection reset")
			})
			assert.True(t, got.Estimated)
			assert.GreaterOrEqual(t, got.Input, int64(5_000), "the whole prompt")
		})
	}
}
