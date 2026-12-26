package agy

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/copilot/copilottest"
	"watchtower/internal/logredact"
	"watchtower/internal/providers"
)

func TestAgyModelsParse(t *testing.T) {
	want := []string{"gemini-4-hydrogen-high", "gemini-4-hydrogen-xhigh", "gemini-4-hydrogen-medium", "gemini-4-hydrogen-low"}
	got, err := parseModels(string(readFile(t, "testdata/l0/models_signed_in.txt")))
	require.NoError(t, err)
	assert.Equal(t, want, got)
	got, err = parseModels("b\tB\r\n\na\tA\nb\tB again\n")
	require.NoError(t, err)
	assert.Equal(t, []string{"b", "a"}, got, "agy's order, each once")
	for name, out := range map[string]string{
		"empty": "", "no name": "gemini\n", "a sentence": "No models\tare here\nNo models at all\n", "an odd id": "a b\tA\n",
	} {
		_, err := parseModels(out)
		assert.Equal(t, providers.InvalidOutput, failureOf(t, err).Category, name)
	}
}

func TestAgyModels(t *testing.T) {
	t.Run("signed in", func(t *testing.T) {
		bin := writeAgy(t, t.TempDir(), `[ "$*" = models ] || exit 2; echo "Fetching available models..." >&2; printf 'm-low\tM (Low)\n'`)
		got, err := Models(t.Context(), envWith(bin))
		require.NoError(t, err)
		assert.Equal(t, []string{"m-low"}, got)
	})
	for name, c := range map[string]struct {
		body string
		want providers.ErrorCategory
	}{
		"signed out":            {`echo "Fetching available models..."; echo "Error: Please sign in to view available models. Launch the CLI without arguments to sign in. user@example.com" >&2; exit 1`, providers.Auth},
		"signed out, on stdout": {`echo "Error: Please sign in to view available models."; exit 1`, providers.Auth},
		"another exit 1":        {"echo no network, user@example.com >&2; exit 1", providers.Transport},
		"much on stderr":        {"yes | head -c 200000 >&2; exit 1", providers.Transport},
		"other exit":            {"echo user@example.com >&2; exit 7", providers.Transport},
		"too long":              {"exec yes", providers.InvalidOutput},
		"no list yet":           {"exit 0", providers.InvalidOutput},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Models(t.Context(), envWith(writeAgy(t, t.TempDir(), c.body)))
			assert.Equal(t, c.want, failureOf(t, err).Category)
			assert.NotContains(t, err.Error(), "user@")
			assert.Less(t, len(logredact.Full(err)), 8<<10)
		})
	}
	t.Run("the owner sees why", func(t *testing.T) {
		_, err := Models(t.Context(), envWith(writeAgy(t, t.TempDir(), "echo no network >&2; exit 1")))
		require.Error(t, err)
		assert.Contains(t, logredact.Full(err), "no network")
		assert.NotContains(t, err.Error(), "no network")
		assert.NotContains(t, err.Error(), "Sign in")
	})
	t.Run("not installed", func(t *testing.T) {
		_, err := Models(t.Context(), envWith(""))
		assert.Equal(t, providers.Transport, failureOf(t, err).Category)
	})
	t.Run("hangs until the deadline", func(t *testing.T) {
		bin := copilottest.Write(t, copilottest.Fake{Hang: true}, true)
		releaseStalled(t, bin)
		started := make(chan error, 1)
		prev := withModelsTimeout
		t.Cleanup(func() { withModelsTimeout = prev })
		withModelsTimeout = func(ctx context.Context) (context.Context, context.CancelFunc) {
			e := expired{Context: ctx, done: make(chan struct{})}
			go func() {
				_, err := bin.Started()
				started <- err
				close(e.done)
			}()
			return e, func() {}
		}
		_, err := Models(t.Context(), envWith(bin.Path))
		bin.Release()
		require.NoError(t, <-started)
		assert.Equal(t, providers.Timeout, failureOf(t, err).Category)
		require.NoError(t, bin.Exited(), "the whole group is gone")
	})
}

// A listed model becomes the model and the thought level of the session. The
// caller's own string stays the one of the ledger and the usage.
func TestAgyModelOptions(t *testing.T) {
	for _, c := range []struct{ spec, model, level string }{
		{"gemini-4-hydrogen-low", "gemini-4-hydrogen", "low"},
		{"gemini-4-hydrogen-xhigh", "gemini-4-hydrogen", "xhigh"},
		{"gemini-4-hydrogen", "gemini-4-hydrogen", ""},
		{"gemini-4-hydrogen-fast", "gemini-4-hydrogen-fast", ""},
		{"-high", "-high", ""},
		{"", "", ""},
	} {
		model, level := splitModel(c.spec)
		assert.Equal(t, [2]string{c.model, c.level}, [2]string{model, level}, c.spec)
	}

	for spec, want := range map[string]struct{ has, hasNot, ledger string }{
		"gemini-4-hydrogen-low": {`"configId":"thought_level","value":"low"`, "", "gemini-4-hydrogen-low"},
		"gemini-4-hydrogen":     {"", "thought_level", "gemini-4-hydrogen"},
		"":                      {"", "thought_level", "gemini-4-hydrogen"},
	} {
		t.Run("runs "+spec, func(t *testing.T) {
			calls := ledger(t)
			f := newFakeAgy(t)
			_, usage, _, err := NewGenerator("light", spec, f.cfg).Generate(ctxFor(t), "", "user", "")
			require.NoError(t, err)
			options := normal(f.requests(t, "session/set_config_option"))
			assert.Contains(t, options, want.has)
			if want.hasNot != "" {
				assert.NotContains(t, options, want.hasNot)
			}
			assert.Equal(t, want.ledger, usage.Model)
			require.Len(t, calls(), 1)
			assert.Equal(t, want.ledger, calls()[0].Model)
		})
	}
	t.Run("an unknown one", func(t *testing.T) {
		calls := ledger(t)
		f := newFakeAgy(t)
		_, _, _, err := NewGenerator("light", "gemini-4-hydrogen-fast", f.cfg).Generate(ctxFor(t), "", "user", "")
		assert.Equal(t, providers.Model, failureOf(t, err).Category)
		assert.Empty(t, f.requests(t, "session/prompt"))
		assert.Empty(t, calls(), "no model was called")
	})
}

// normal is the params of requests as one text without the session's id, which
// can stand between the fields.
func normal(params []string) string {
	text := strings.Join(params, "\n")
	for {
		i := strings.Index(text, `"sessionId":"`)
		if i < 0 {
			return text
		}
		end := i + len(`"sessionId":"`)
		end += strings.IndexByte(text[end:], '"') + 1
		text = text[:i] + strings.TrimPrefix(text[end:], ",")
	}
}
