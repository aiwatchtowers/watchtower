package copilot

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
)

// TestFolderLive_ServerLifetime: does the real Copilot keep an MCP server until
// its turn is over? In a home of its own, on the owner's sign-in and quota.
func TestFolderLive_ServerLifetime(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("copilot")
	require.NoError(t, err)
	home, tmp, work := t.TempDir(), t.TempDir(), t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	name := serverName()
	watch := &toolWatch{tools: name, mounted: true}
	env := append(childEnv(ctx, os.Environ()), homeVar+"="+home, tempVar+"="+tmp)
	live.Version(env, bin, "--no-auto-update", "--version")
	conn, err := acpkit.Start(ctx, acpkit.Spec{
		Argv: launchArgs(bin, "", name, true), Env: env,
		Dir: work, Gate: watch, MCPServers: []acpkit.MCPServer{{Name: name, Command: live.Command, Args: live.Args}},
	})
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	session, err := conn.NewSession(ctx, work, nil, sessionOptions)
	require.NoError(t, err)

	chunks, text := make(chan ai.StreamChunk), make(chan string, 1)
	go func() {
		var b strings.Builder
		for c := range chunks {
			if c, show := watch.pass(c); show {
				b.WriteString(c.Text)
			}
		}
		text <- b.String()
	}()
	blocks, err := promptBlocks("", live.Prompt, nil)
	require.NoError(t, err)
	res, err := session.Prompt(ctx, blocks, chunks)
	close(chunks)
	answer := <-text
	require.NoError(t, err)
	require.NoError(t, watch.err())
	t.Logf("model=%s, stop=%s", session.Model, res.StopReason)
	require.NoError(t, stopError(res.StopReason))
	live.Report(answer)
	_ = conn.Close()
	live.Closed()
}
