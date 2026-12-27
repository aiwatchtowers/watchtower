package agy

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"watchtower/internal/ai"
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/logredact"
)

// TestFolderLive_ServerLifetime: does the real agy keep an MCP server until its
// turn is over? In a private root of its own, on the owner's sign-in and quota.
func TestFolderLive_ServerLifetime(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("agy")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	live.Version(os.Environ(), bin, "--version")

	r := turnRequest{
		env: harness.Env{Config: &config.Config{}}, user: live.Prompt, chat: true, workDir: t.TempDir(),
		mcp: []acpkit.MCPServer{{Name: serverName, Command: live.Command, Args: live.Args}},
	}
	blocks, err := promptBlocks("", r.user, nil)
	require.NoError(t, err)
	a, err := open(ctx, r)
	if err != nil {
		t.Fatal(logredact.Full(err))
	}
	defer a.end()
	var answer strings.Builder
	_, res, _, err := a.turn(ctx, r, time.Now(), blocks, true, func(c ai.StreamChunk) { answer.WriteString(c.Text) })
	if err != nil {
		t.Fatal(logredact.Full(err))
	}
	t.Logf("model=%s", res.model)
	live.Report(answer.String())
	_ = a.conn.Close()
	live.Closed()
}
