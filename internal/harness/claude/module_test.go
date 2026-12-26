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
	"watchtower/internal/agentlog"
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

// The recipe's resume argv and positional prompt rebuild today's resume
// and first-prompt commands (the Desktop fills the recipe the same way,
// ClaudeLaunchArgvGoldenTests).
func TestModule_LaunchRecipeIsTodaysResumeAndPromptCommand(t *testing.T) {
	r := module{}.LaunchRecipe()
	const id = "7d3c1e8a-0000-4000-8000-000000000001"
	fill := func(words []string) string {
		out := make([]string, len(words))
		for i, a := range words {
			a = strings.ReplaceAll(a, harness.PlaceholderSessionID, id)
			out[i] = strings.ReplaceAll(a, harness.PlaceholderResumeID, id)
		}
		return strings.Join(out, " ")
	}
	assert.Equal(t, adapter{}.LaunchCommand(sessionagent.Start{SessionID: id, Resume: true}).Command,
		"exec "+r.Binary+" "+fill(r.ResumeArgs))
	require.Equal(t, harness.PromptPositional, r.Prompt)
	prompt := "-fix it"
	want := adapter{}.LaunchCommand(sessionagent.Start{SessionID: id, Prompt: &prompt})
	env := sessionagent.FirstPromptEnv
	assert.Equal(t, want.Command,
		"exec /bin/sh -c 'exec env -u "+env+" "+r.Binary+" "+fill(r.Args)+` "$`+env+`"'`)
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
	// FindBinary's last resort is the bare name "claude" (exec reports the
	// miss): that is no install found.
	bare0 := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Binary: func() (string, error) { return "claude", nil }}}}
	assert.Equal(t, harness.AuthNotInstalled, setup{}.AuthStatus(context.Background(), bare0))
	// The Desktop signs in with `claude auth login` (ClaudeSessionAgent).
	assert.Equal(t, []string{"claude", "auth", "login"}, setup{}.LoginArgv())
	assert.Contains(t, setup{}.InstallRecipe().Native, "claude.ai/install.sh")
	// The cask and npm package the Desktop's updater upgrades.
	assert.Equal(t, "claude-code", setup{}.InstallRecipe().BrewCask)
	assert.Equal(t, "@anthropic-ai/claude-code", setup{}.InstallRecipe().NPM)
}

func TestModule_TranscriptDir(t *testing.T) {
	e := harness.Env{Overrides: map[harness.ID]harness.Override{ID: {Home: func() string { return "/x/.claude" }}}}
	assert.Equal(t, "/x/.claude", module{}.TranscriptDir(e))
	// $CLAUDE_CONFIG_DIR is never read: the transcripts stay under ~/.claude.
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(home, ".claude"), module{}.TranscriptDir(harness.Env{}))
	// No home dir: ".claude", agentlog.DefaultClaudeDir's answer.
	t.Setenv("HOME", "")
	assert.Equal(t, agentlog.DefaultClaudeDir(), module{}.TranscriptDir(harness.Env{}))
	assert.Equal(t, ".claude", module{}.TranscriptDir(harness.Env{}))
}

// TestModule_LegacyHookCommandsCoverTheInstall: every hook line the folder
// install writes (claudeHookSpecs) is one of LegacyHookCommands, so an
// installed line always finds its module and event.
func TestModule_LegacyHookCommandsCoverTheInstall(t *testing.T) {
	sa, ok := harness.As[harness.SessionAgent](module{})
	require.True(t, ok)
	declared := map[string]string{}
	for _, l := range sa.LegacyHookCommands() {
		assert.Contains(t, harness.HookEvents(), l.Event, l.Command)
		declared[l.Command] = l.Event
	}
	for _, s := range HookSpecs() {
		line := s.Subcommand + " " + harness.PlaceholderWorkbenchID + s.Flags
		assert.Contains(t, declared, line, "installed hook line %q", line)
	}
}
