package claude

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/providers"
)

// TestAOHClaudeAuthRouteLookupBounded: a login shell that hangs while the
// claude PATH or binary is looked up does not hold the ask past its
// context: the ask ends with ctx's error, so the cache's refresh ends and
// a later one can run.
func TestAOHClaudeAuthRouteLookupBounded(t *testing.T) {
	hang := make(chan struct{})
	t.Cleanup(func() { close(hang) })
	ask := func(l *signInLookup) error {
		ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()
		_, err := l.ask(ctx, "")
		return err
	}
	stuckPATH := newSignInLookup(func() string { <-hang; return "" }, func(string) string { return "" })
	require.ErrorIs(t, ask(stuckPATH), context.DeadlineExceeded, "PATH lookup")
	require.ErrorIs(t, ask(stuckPATH), context.DeadlineExceeded, "a later ask ends too")
	stuckFind := newSignInLookup(func() string { return "/usr/bin" }, func(string) string { <-hang; return "" })
	require.ErrorIs(t, ask(stuckFind), context.DeadlineExceeded, "binary lookup")

	// A configured claude that is there skips the stuck default discovery:
	// the ask reaches the CLI (a stub answering plan).
	bin := filepath.Join(t.TempDir(), "claude")
	require.NoError(t, os.WriteFile(bin, []byte("#!/bin/sh\necho '{\"loggedIn\":true,\"authMethod\":\"claude.ai\"}'\n"), 0o755))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := stuckFind.ask(ctx, bin)
	require.NoError(t, err)
	assert.Equal(t, providers.SignInPlan, got)
}
