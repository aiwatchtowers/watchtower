package claude

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/providers"
	"watchtower/internal/providers/caps"
	"watchtower/internal/sessionagent"
)

// The registered module is the one agentkind and providers read: its rows
// must be today's, word for word (no visible change, ask #2489).
func TestModule_RegisteredRowsKeepTodaysValues(t *testing.T) {
	h, err := harness.Lookup(ID)
	require.NoError(t, err)
	assert.Equal(t, "claude-code", agentkind.Claude.Label())
	assert.Equal(t, "Claude Code", agentkind.Claude.DisplayName())
	assert.Equal(t, "claude_code", h.Info().WireAgent)

	want, ok := caps.For("claude")
	require.True(t, ok)
	assert.Equal(t, want, h.Caps().LLM)
	p, ok := providers.Lookup("claude")
	require.True(t, ok)
	assert.Equal(t, want, p.Caps)

	c := h.Caps()
	assert.False(t, c.LaunchViaCLI)
	assert.True(t, c.AssistantConnectors)
	assert.Equal(t, want.Quota, c.Quota)
	assert.Equal(t, sessionagent.MustFor(agentkind.Claude).Caps(), c.Session)

	for _, facet := range []bool{
		is[harness.SessionAgent](h), is[harness.LLM](h), is[harness.Feed](h),
	} {
		assert.True(t, facet)
	}
}

func is[T any](h harness.Harness) bool { _, ok := harness.As[T](h); return ok }

// The recipe filled with an id is the command LaunchCommand runs for a new
// session today.
func TestModule_LaunchRecipeIsTodaysNewSessionCommand(t *testing.T) {
	r := module{}.LaunchRecipe()
	const id = "7d3c1e8a-0000-4000-8000-000000000001"
	args := make([]string, len(r.Args))
	for i, a := range r.Args {
		args[i] = strings.ReplaceAll(a, harness.PlaceholderSessionID, id)
	}
	got := "exec " + r.Binary + " " + strings.Join(args, " ")
	assert.Equal(t, adapter{}.LaunchCommand(sessionagent.Start{SessionID: id}).Command, got)
}

func TestModule_ClassifyFailure(t *testing.T) {
	typed := providers.WithFailure("claude", providers.Quota, assert.AnError)
	assert.Equal(t, providers.Quota, module{}.ClassifyFailure(typed).Category)
	f := module{}.ClassifyFailure(assert.AnError)
	assert.Equal(t, providers.Unknown, f.Category)
	assert.Equal(t, "claude", f.Provider)
}

func TestSetup_BinaryAndAuth(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o755))
	none := harness.Env{Overrides: map[harness.ID]harness.Override{
		ID: {Binary: func() (string, error) { return "", os.ErrNotExist }},
	}}

	// A configured file wins; a configured directory or missing path falls
	// to the finder.
	p, bare := setup{}.Binary(harness.Env{Config: &config.Config{ClaudePath: bin}, Overrides: none.Overrides})
	assert.Equal(t, bin, p)
	assert.Equal(t, "claude", bare)
	p, _ = setup{}.Binary(harness.Env{Config: &config.Config{ClaudePath: dir}, Overrides: none.Overrides})
	assert.Empty(t, p)
	found := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return bin, nil }}}}
	p, _ = setup{}.Binary(found)
	assert.Equal(t, bin, p)

	assert.Equal(t, harness.AuthNotInstalled, setup{}.AuthStatus(context.Background(), none))
	assert.Equal(t, harness.AuthUnknown, setup{}.AuthStatus(context.Background(), found))
	assert.Nil(t, setup{}.LoginArgv())
	assert.Contains(t, setup{}.InstallRecipe().Command, "claude.ai/install.sh")
}

func TestModule_TranscriptDir(t *testing.T) {
	e := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return "/x/.claude" }}}}
	assert.Equal(t, "/x/.claude", module{}.TranscriptDir(e))
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".claude"), module{}.TranscriptDir(harness.Env{}))
}
