package cmd

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"os/signal"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/config"
	"watchtower/internal/digest"
	"watchtower/internal/harness/localserver"
	"watchtower/internal/localonly"
)

// Files that do not say the switch is off, whatever they look like.
var notAnAnswer = map[string]string{
	"empty":                    "",
	"no section":               "ai:\n  provider: claude\n",
	"cut before the section":   "ai:\n",
	"cut after the name":       "ai:\n  local_only:\n",
	"cut inside the section":   "ai:\n  local_only:\n    model: local-model\n",
	"cut before the value":     "ai:\n  local_only:\n    enabled:\n",
	"cut before the sources":   "ai:\n  local_only:\n    enabled: true\n    model: local-model\n",
	"cut after the word":       "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources:\n",
	"the list is a text":       "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: \"\"\n",
	"the list is a mapping":    "ai:\n  local_only:\n    enabled: true\n    model: local-model\n    sources: {}\n",
	"not YAML":                 "ai: [broken\n",
	"not YAML, names the key":  "ai: [broken\nlocal_only: x\n",
	"a value of another shape": "ai:\n  local_only: off\n",
}

func TestLocalOnlySettings_OnceOnOnlyAnExplicitOffTurnsItOff(t *testing.T) {
	for name, yaml := range notAnAnswer {
		t.Run(name, func(t *testing.T) {
			cfg, _ := localOnlyConfig(t, slackTicked)
			emptyOllama(t)
			gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
			requireHeld(t, gen)

			require.NoError(t, os.WriteFile(flagConfig, []byte(yaml), 0o600))
			requireHeld(t, gen)
			media := newMediaPipeline(cfg, nil, gen, nil)
			assert.Contains(t, media.HiddenParentKinds(), "slack")

			require.NoError(t, os.WriteFile(flagConfig, []byte(switchOff), 0o600))
			requireCloud(t, gen)

			require.NoError(t, os.WriteFile(flagConfig, []byte(yaml), 0o600))
			requireHeld(t, gen) // it was on once in this process
		})
	}
}

// The config of a process that starts with the switch on counts as the first
// read: the file may be bad at the first call already.
func TestLocalOnlySettings_StartedOnAndEmptyAtTheFirstCall(t *testing.T) {
	cfg, _ := localOnlyConfig(t, slackTicked)
	emptyOllama(t)
	gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
	require.NoError(t, os.WriteFile(flagConfig, nil, 0o600))
	requireHeld(t, gen)
}

// Someone who never turned the switch on loses nothing over a broken file.
func TestLocalOnlySettings_NeverOnGoesOnAsBefore(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml string
		held bool
	}{
		"empty":                    {"", false},
		"no section":               {"ai:\n  provider: claude\n", false},
		"typo elsewhere":           {"sync: [broken\n", false},
		"invalid value elsewhere":  {"ai:\n  provider: nobody\n", false},
		"broken, names the switch": {"ai:\n  local_only:\n    enabled: true\nsync: [broken\n", true},
		"broken, any case":         {"AI:\n  Local_Only: [\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := localOnlyConfig(t, "")
			emptyOllama(t)
			gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
			require.NoError(t, os.WriteFile(flagConfig, []byte(tc.yaml), 0o600))
			if tc.held {
				requireHeld(t, gen)
			} else {
				requireCloud(t, gen)
			}
		})
	}

	t.Run("file gone", func(t *testing.T) {
		cfg, _ := localOnlyConfig(t, "")
		gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
		require.NoError(t, os.Remove(flagConfig))
		requireCloud(t, gen)
	})
	t.Run("cannot be opened", func(t *testing.T) {
		cfg, _ := localOnlyConfig(t, "")
		gen := routedGenerator(cfg, &reloadGenerator{provider: "cloud"}, nil, 0)
		flagConfig = filepath.Dir(flagConfig) // nothing shows whether it names the switch
		requireHeld(t, gen)
	})
}

// blockingLocal answers after five minutes, or stops with its context.
type blockingLocal struct{}

func (blockingLocal) Generate(ctx context.Context, _, _, _ string) (string, *digest.Usage, string, error) {
	select {
	case <-ctx.Done():
		return "", nil, "", ctx.Err()
	case <-time.After(5 * time.Minute):
		return "late", nil, "", nil
	}
}

// A signal stops a local call also after the deadline its caller set has
// passed: notifyShutdownContext marks its context (localonly.WithStop).
func TestShutdown_StopsALocalCallPastItsCallersDeadline(t *testing.T) {
	cfg, _ := localOnlyConfig(t, slackTicked)
	here := func(context.Context, string, string) (localserver.State, error) {
		return localserver.State{Reachable: true, Installed: true, OnThisMac: true, ContextTokens: 64_000}, nil
	}
	gen := localonly.Wrap(cfg, &reloadGenerator{provider: "cloud"}, localonly.Deps{
		Settings:   func() (config.AIConfig, error) { return cfg.AI, nil },
		Schema:     func(string) *jsonschema.Schema { return &jsonschema.Schema{Type: "object"} },
		Consent:    func(context.Context) error { return nil },
		Allowed:    func() error { return nil },
		CheckLocal: here, CheckOnThisMac: here,
		NewLocal: func(string, string) digest.Generator { return blockingLocal{} },
	})
	// The runtime's signal goroutine must start outside the bubble.
	c := make(chan os.Signal, 1)
	signal.Notify(c, syscall.SIGWINCH)
	signal.Stop(c)

	synctest.Test(t, func(t *testing.T) {
		process, shutdown := notifyShutdownContext(slackCall(), silentShutdownLogf)
		defer shutdown()
		ctx, cancel := context.WithTimeout(process, time.Second)
		defer cancel()
		time.AfterFunc(time.Minute, shutdown)
		start := time.Now()
		_, _, _, err := gen.Generate(ctx, "s", "u", "")
		assert.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, time.Minute, time.Since(start))
	})
}
