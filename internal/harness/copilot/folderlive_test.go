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
	"watchtower/internal/config"
	"watchtower/internal/harness"
	"watchtower/internal/harness/acpkit"
	"watchtower/internal/harness/acpkit/acpkittest"
	"watchtower/internal/harness/llmclient"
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

// TestFolderLive_Turn: turns over a folder through the module's client and the
// real Copilot, on the owner's sign-in. Each subtest is one request.
func TestFolderLive_Turn(t *testing.T) {
	live := acpkittest.NewFolderLive(t, string(ID))
	bin, err := exec.LookPath("copilot")
	require.NoError(t, err)
	stub := loginHome
	loginHome = rememberAnswer(askLoginHome)
	t.Cleanup(func() { loginHome = stub })
	live.Version(append(os.Environ(), "HOME="+t.TempDir(), homeVar+"="+t.TempDir()), bin, "--no-auto-update", "--version")
	acpkittest.FolderTurns{
		Server: []string{live.Command},
		Client: func(t *testing.T, _, folder string) ai.Provider {
			return folderClient(t, acpkittest.LiveConfig(t, string(ID), bin), os.Getenv(acpkittest.EnvLiveModel), folder)
		},
		Calls: ledger, NoTools: folderNoTools, Tool: folderToolName, Long: 20 * time.Second, Words: 800,
	}.Run(t)
}

// The turns of TestFolderLive_Turn hold with a stand-in for Copilot.
func TestFolderTurn_StandIn(t *testing.T) {
	acpkittest.FolderTurns{
		Server: acpkittest.Command(t, acpkittest.FolderServer),
		Client: func(t *testing.T, turn, folder string) ai.Provider {
			scenario := acpkittest.FolderAgent
			if turn == "cancelled" {
				scenario = acpkittest.FolderAgentStalls
			}
			f := kitFake(t, scenario, "%s-%s")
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
	client := build.NewQuerier(llmclient.Options{Config: cfg, Model: model, NoMCP: true, ReadFolder: folder, ToolEvents: true})
	return client
}

var folderNoTools = []error{acpkit.ErrToolsNotStarted, acpkit.ErrToolsStopped}

// folderToolName is how the client tells of a folder tool.
const folderToolName = "mcp__watchtower__%s"
