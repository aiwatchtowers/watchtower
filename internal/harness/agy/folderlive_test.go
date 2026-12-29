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
	"watchtower/internal/harness/llmclient"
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

// TestFolderLive_Turn: turns over a folder through the module's client and the
// real agy, on the owner's sign-in. Each subtest is one request.
func TestFolderLive_Turn(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("agy")
	require.NoError(t, err)
	live.Version(os.Environ(), bin, "--version")
	acpkittest.FolderTurns{
		Server: []string{live.Command},
		Client: func(t *testing.T, _, folder string) ai.Provider {
			return folderClient(t, acpkittest.LiveConfig(t, string(ID), bin), os.Getenv(acpkittest.EnvLiveModel), folder)
		},
		Calls: ledger, NoTools: folderNoTools, Tool: folderToolName, Long: 20 * time.Second, Words: 800,
	}.Run(t)
}

// The turns of TestFolderLive_Turn hold with a stand-in for agy.
func TestFolderTurn_StandIn(t *testing.T) {
	acpkittest.FolderTurns{
		Server: acpkittest.Command(t, acpkittest.FolderServer),
		Client: func(t *testing.T, turn, folder string) ai.Provider {
			scenario := acpkittest.FolderAgent
			if turn == "cancelled" {
				scenario = acpkittest.FolderAgentStalls
			}
			f := kitAgy(t, scenario, mcpTool)
			return folderClient(t, acpkittest.LiveConfig(t, string(ID), f.cfg.Agents[string(ID)].Path), "", folder)
		},
		Calls: ledger, NoTools: folderNoTools, Tool: folderToolName,
	}.Run(t)
}

// folderClient is the client of the registered module for a folder turn, in a
// workspace of its own.
func folderClient(t *testing.T, cfg *config.Config, model, folder string) ai.Provider {
	t.Helper()
	h, err := harness.Lookup(ID)
	require.NoError(t, err)
	build, ok := harness.As[llmclient.Builder](h)
	require.True(t, ok)
	return build.NewQuerier(llmclient.Options{Config: cfg, Model: model, NoMCP: true, ReadFolder: folder, ToolEvents: true})
}

var folderNoTools = []error{acpkit.ErrToolsNotStarted, acpkit.ErrToolsStopped}

// folderToolName is how the client tells of a folder tool.
const folderToolName = "mcp__watchtower__%s"
