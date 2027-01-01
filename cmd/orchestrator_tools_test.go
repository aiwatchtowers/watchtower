package cmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/harness/opencode/opencodetest"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessionhost"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchfolders"
)

// TestStartRequest_CarriesTheParent: the chat's start and its
// restart's placed start reach the session port's request with their
// parent; no parent stays 0, no target nil.
func TestStartRequest_CarriesTheParent(t *testing.T) {
	req := orchestratorStartRequest(orchestrator.StartRequest{WorkbenchID: 7, TargetID: 9, Brief: "go", Agent: "codex",
		FolderID: 3, ParentSessionID: 11})
	assert.EqualValues(t, 7, req.Workbench)
	require.NotNil(t, req.Target)
	assert.EqualValues(t, 9, *req.Target)
	assert.Equal(t, "go", req.Brief)
	assert.True(t, req.BriefByOthers, "the chat's model wrote it")
	assert.Equal(t, "codex", req.Agent)
	assert.EqualValues(t, 3, req.FolderID)
	assert.EqualValues(t, 11, req.ParentSessionID)

	req = orchestratorStartRequest(orchestrator.StartRequest{WorkbenchID: 7, Brief: "look"})
	assert.Nil(t, req.Target)
	assert.Zero(t, req.ParentSessionID)

	port := &fakeWatchmanPort{}
	_, _, startIn := watchmanStarts(port)
	_, err := startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Dir: "/tmp/acme", ParentSessionID: 11})
	require.NoError(t, err)
	assert.EqualValues(t, 11, port.req.ParentSessionID)
	_, err = startIn(context.Background(), watchmanact.StartPlace{WorkbenchID: 7, TargetID: 9, Dir: "/tmp/acme"})
	require.NoError(t, err)
	assert.Zero(t, port.req.ParentSessionID)
}

// The Watchman chat's start_session is Watchman's start: an agent nothing
// guards is refused before anything else is read (the workbench named here
// does not exist, so an unmarked start would fail on it instead).
func TestOrchestratorStart_IsWatchmansStart(t *testing.T) {
	opencodetest.Unguarded(t)
	fx := newOrchestratorFx(t)
	deps := orchestratorToolDeps(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	_, err := deps.Start(context.Background(), orchestrator.StartRequest{WorkbenchID: fx.wb + 1000, Agent: "opencode", Brief: "b"})
	var refusal *workbenchfolders.Refusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, workbenchfolders.CodeAgentUnguarded, refusal.Code)
}

// restart_session asks the same rule before its stop: the wired check
// refuses an agent nothing guards and passes the others.
func TestOrchestratorCheckAgent_IsWatchmansStartsRule(t *testing.T) {
	fx := newOrchestratorFx(t)
	deps := orchestratorToolDeps(&config.Config{ActiveWorkspace: "test-ws"}, fx.d)
	require.NotNil(t, deps.CheckAgent)
	require.NoError(t, deps.CheckAgent(context.Background(), "opencode"), "as shipped")
	opencodetest.Unguarded(t)
	var unguarded int
	for _, kind := range agentkind.All() {
		err := deps.CheckAgent(context.Background(), string(kind))
		if !kind.Unguarded() {
			require.NoError(t, err, kind)
			continue
		}
		unguarded++
		var refusal *workbenchfolders.Refusal
		require.ErrorAs(t, err, &refusal, kind)
		assert.Equal(t, workbenchfolders.CodeAgentUnguarded, refusal.Code)
	}
	assert.NotZero(t, unguarded, "no agent to refuse")
}

// close_session removes the closed session's own folder through this
// process's session port: with no host there is no run to keep it for.
func TestOrchestratorRemoveFolder_TakesTheDeletedSessionsFolder(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(sessionhost.SocketEnv, filepath.Join(shortTempDir(t), "none.sock"))
	fx := newOrchestratorFx(t)
	cfg := &config.Config{ActiveWorkspace: "test-ws"}
	folder := filepath.Join(filepath.Dir(cfg.DBPath()), "sessions", "9001")
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "opencode"), 0o700))
	deps := orchestratorToolDeps(cfg, fx.d)
	require.NoError(t, deps.RemoveFolder(context.Background(), 9001))
	assert.NoDirExists(t, folder)
}
