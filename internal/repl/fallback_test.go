package repl

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"watchtower/internal/harness/claude"
	"watchtower/internal/providers"
)

// TestREPL_FallbackStaysClaude: with no AIProvider the REPL still runs
// Claude with the strong Claude model, whatever provider the config names.
func TestREPL_FallbackStaysClaude(t *testing.T) {
	r, _ := newTestREPL(t)
	r.deps.Config.AI.Provider = "codex"
	r.deps.Config.ClaudePath = "/usr/bin/false"
	c, ok := r.aiProvider().(*claude.Client)
	require.True(t, ok, "the fallback is not the Claude client: %T", r.aiProvider())
	args := c.ArgsForTest("sys", "user")
	_, strong := providers.ResolveModelsFor(r.deps.Config, "claude")
	_, codexStrong := providers.ResolveModelsFor(r.deps.Config, "codex")
	require.NotEqual(t, codexStrong, strong)
	i := slices.Index(args, "--model")
	require.GreaterOrEqual(t, i, 0, "%v", args)
	require.Equal(t, strong, args[i+1])
}
