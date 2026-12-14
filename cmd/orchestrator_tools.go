package cmd

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/askanswer"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/orchestrator"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchmanact"
	"watchtower/internal/watchmangoal"
)

// orchestratorToolDeps wires the Watchman chat's write tools to this
// workspace. The session port opens on the first call that needs it, so a
// registry built for a listing (or a read) dials nothing.
func orchestratorToolDeps(cfg *config.Config, database *db.DB) orchestrator.ToolDeps {
	var (
		once sync.Once
		port *sessionstart.Port
	)
	portOf := func() *sessionstart.Port {
		once.Do(func() { port = sessionstart.NewPort(sessionStartDeps(cfg, database), nil) })
		return port
	}
	// The tools run inside the MCP server, whose stdout is the protocol: the
	// arming nudge and the learner's wake write their warnings to stderr.
	quiet := &cobra.Command{}
	quiet.SetErr(os.Stderr)
	return orchestrator.ToolDeps{
		Workspace: cfg.WorkspaceDir(),
		HandOver: watchmangoal.Deps{
			DB:         database,
			Git:        watchmanGit,
			ArmedRoots: func(ctx context.Context) (map[string]bool, error) { return watchmanact.ArmedRoots(ctx, database) },
			Sync: func(ctx context.Context, before map[string]bool) watchmangoal.SyncResult {
				return watchmanact.SyncArming(ctx, cfg.WorkspaceDir(), database, before, func() { watchmanArmingNudge(quiet, cfg) })
			},
		},
		WakeLearner: func() { watchmanLearnerWake(quiet, cfg) },
		Run: func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error) {
			// The dial-only list first: a read never starts a session host.
			live, err := sessioncleanup.LiveRows(portOf().Runs(ctx))
			if err != nil || !live[sessionID] {
				return askanswer.LiveRun{}, false, err
			}
			return portOf().Live(ctx, sessionID)
		},
		Start: func(ctx context.Context, r orchestrator.StartRequest) (orchestrator.StartResult, error) {
			res, err := portOf().Start(ctx, orchestratorStartRequest(r))
			return orchestrator.StartResult{SessionID: res.SessionID, State: res.State}, err
		},
		StartIn: func(ctx context.Context, p watchmanact.StartPlace) (int64, error) {
			_, _, startIn := watchmanStarts(portOf())
			return startIn(ctx, p)
		},
		Stop: func(ctx context.Context, sessionID int64, launch uint64) error {
			_, stop, _ := watchmanStarts(portOf())
			return stop(ctx, sessionID, launch)
		},
		CheckFolder: func(ctx context.Context, wb, folderID int64, sub bool) error {
			return sessionstart.CheckFolder(ctx, database, wb, folderID, sub) //nolint:wrapcheck // a Refusal naming the folder
		},
		Answer: func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error) {
			// A fresh Answerer per call, with no held store: a line it holds
			// dies with it, and the tool queues it as a chat message instead.
			return askanswer.New(askanswer.Deps{DB: database, Sessions: portOf()}).Answer(ctx, r) //nolint:wrapcheck // the tool names the ask
		},
		WakeMessages:    func() { wakeSessionMessages(cfg) },
		WakeAutomations: func() { _, _ = wakeAutomations(cfg) },
		Now:             time.Now,
	}
}

// orchestratorStartRequest is the chat's start as the session port's request.
func orchestratorStartRequest(r orchestrator.StartRequest) handlers.StartRequest {
	req := handlers.StartRequest{Workbench: r.WorkbenchID, Brief: r.Brief, Agent: r.Agent, FolderID: r.FolderID,
		ParentSessionID: r.ParentSessionID}
	if r.TargetID > 0 {
		req.Target = &r.TargetID
	}
	return req
}
