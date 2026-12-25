package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/localonly"
	"watchtower/internal/providerrouting"
	"watchtower/internal/providers"
	"watchtower/internal/sessions"
)

// sendLeaf is a provider's command that counts the prompts it was given, and
// runs on, when set, for each.
type sendLeaf struct {
	sent int
	on   func() error
}

func (l *sendLeaf) Generate(context.Context, string, string, string) (string, *digest.Usage, string, error) {
	l.sent++
	if l.on != nil {
		if err := l.on(); err != nil {
			return "", nil, "", err
		}
	}
	return "cloud", nil, "", nil
}

func (l *sendLeaf) GenerateWithImage(ctx context.Context, s, u, _, _ string) (string, *digest.Usage, error) {
	text, usage, _, err := l.Generate(ctx, s, u, "")
	return text, usage, err
}

// requireNotSent asserts that a call which had passed the guard was put off.
func requireNotSent(t *testing.T, leaf *sendLeaf, err error) {
	t.Helper()
	require.Error(t, err)
	assert.True(t, digest.ProviderDeferred(err), "no attempt is spent: %v", err)
	assert.NotNil(t, localonly.AsWait(err), "the work waits: %v", err)
	assert.True(t, localonly.NotSent(err), "no tokens are charged: %v", err)
	assert.Zero(t, leaf.sent, "the raw text went to the cloud after the tick")
}

// A source ticked while a call to the cloud waits for a free worker holds for
// that call too: it has not been sent yet.
func TestLocalOnlySend_TickWhileWaitingForAWorker(t *testing.T) {
	calls := map[string]func(context.Context, digest.Generator) error{
		"text": func(ctx context.Context, g digest.Generator) error {
			_, _, _, err := g.Generate(digest.WithSource(ctx, "digest.channel"), "s", "u", "")
			return err
		},
		"image": func(ctx context.Context, g digest.Generator) error {
			ig, ok := digest.ImageCapable(g, ctx)
			require.True(t, ok)
			ctx = digest.WithRawSources(digest.WithSource(ctx, "media.describe"), digest.RawSlack)
			_, _, err := ig.GenerateWithImage(ctx, "s", "u", "image.png", "image/png")
			return err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			emptyOllama(t)
			cfg, write := localOnlyConfig(t, switchOff)
			pool := sessions.NewSessionPool(1)
			t.Cleanup(pool.Close)
			leaf := &sendLeaf{}
			gen := localGuard(cfg, digest.WithCallTimeout(
				digest.NewPooledGenerator(policyCheckedGenerator{inner: leaf, provider: "claude"}, pool), time.Minute))

			busy, err := pool.Acquire(t.Context())
			require.NoError(t, err)
			done := make(chan error, 1)
			go func() { done <- call(slackCall(), gen) }()
			select { // the call waits: it cannot end while the only worker is taken
			case err := <-done:
				t.Fatalf("the call did not wait for a worker: %v", err)
			case <-time.After(50 * time.Millisecond):
			}
			write(slackTicked)
			pool.Release(busy)
			err = <-done
			requireNotSent(t, leaf, err)
			assert.Equal(t, name == "image", errors.Is(err, digest.ErrImageHeld))

			write(switchOff)
			require.NoError(t, call(slackCall(), gen))
			assert.Equal(t, 1, leaf.sent)
		})
	}
}

// The reserve provider is not the model a running call started with: a source
// ticked while the first one ran out of its quota never reaches it.
func TestLocalOnlySend_TickBetweenTwoProviders(t *testing.T) {
	for name, image := range map[string]bool{"text": false, "image": true} {
		t.Run(name, func(t *testing.T) {
			emptyOllama(t)
			cfg, write := localOnlyConfig(t, switchOff)
			cfg.AI.Provider, cfg.AI.ConfiguredProvider = "claude", "claude"
			cfg.AI.Fallback = config.AIFallbackConfig{Enabled: true, Provider: "codex"}
			first := &sendLeaf{on: func() error {
				write(slackTicked)
				return providers.WithFailure("claude", providers.Quota, errors.New("out of quota"))
			}}
			reserve := &sendLeaf{}
			gen := localGuard(cfg, providerrouting.WrapGenerator(cfg, first, func(provider string) digest.Generator {
				if provider == "codex" {
					return policyCheckedGenerator{inner: reserve, provider: provider}
				}
				return policyCheckedGenerator{inner: first, provider: provider}
			}, providerrouting.GeneratorOptions{Router: &providerrouting.Router{}}))

			var err error
			if image {
				ig, ok := digest.ImageCapable(gen)
				require.True(t, ok)
				ctx := digest.WithRawSources(digest.WithSource(slackCall(), "media.describe"), digest.RawSlack)
				_, _, err = ig.GenerateWithImage(ctx, "s", "u", "image.png", "image/png")
			} else {
				_, _, _, err = gen.Generate(slackCall(), "s", "u", "")
			}
			assert.Equal(t, 1, first.sent)
			requireNotSent(t, reserve, err)
		})
	}
}
