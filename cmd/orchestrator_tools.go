package cmd

import (
	"context"
	"fmt"
	"log"
	"os"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/askanswer"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/hub"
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
		// A goal undo's cleared chats: their file folders go after its commit
		// (#3014 F1).
		ChatsGone: func(ids []int64) { removeChatFolders(cfg, ids, os.Stderr) },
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
		// close_session's cleanup is the phone close's (spec 2026-12-13
		// §3.6), its log on stderr: stdout is the MCP protocol.
		Close: orchestratorClose(database, log.New(os.Stderr, "", log.LstdFlags), closeCleanupLock(cfg.DBPath(), cleanupLockWait),
			func(ctx context.Context) (map[int64]time.Time, error) { return portOf().Runs(ctx) }),
		NotifyClosed: func(ctx context.Context, workbenchID, sessionID int64) error {
			return notifySessionClosed(ctx, hubWriteDir, hub.DialContext, workbenchID, sessionID)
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

// orchestratorCloseListTimeout bounds each read of the session host's
// list for a close (the hub's closeListTimeout): a stalled host fails the
// close, its mark taken back, instead of hiding the row.
const orchestratorCloseListTimeout = 10 * time.Second

// orchestratorClose is close_session's cleanup: daemonSessionClose, the
// phone close's own, under lock (closeCleanupLock: one cleanup of a
// repository at a time across processes), with the live sessions filled
// from the session host's list as the hub's closeWithRuns does: Live before
// the cleanup, LiveNow for its re-check before each removal, so a worktree
// another live session (or a run restarted meanwhile) works in is kept. A
// list that fails runs nothing. Kept items come back in the owner's words.
func orchestratorClose(database *db.DB, logger *log.Logger, lock func(context.Context, string) (func(), error),
	runs func(context.Context) (map[int64]time.Time, error)) func(context.Context, int64, int64) (orchestrator.CloseOutcome, error) {
	run := daemonSessionClose(database, logger, lock)
	liveNow := func(ctx context.Context) ([]int64, error) {
		lctx, cancel := context.WithTimeout(ctx, orchestratorCloseListTimeout)
		m, err := runs(lctx)
		cancel()
		live, err := sessioncleanup.LiveRows(m, err)
		if err != nil {
			return nil, fmt.Errorf("listing the running sessions: %w", err)
		}
		ids := make([]int64, 0, len(live))
		for id := range live {
			ids = append(ids, id)
		}
		return ids, nil
	}
	return func(ctx context.Context, workbenchID, sessionID int64) (orchestrator.CloseOutcome, error) {
		live, err := liveNow(ctx)
		if err != nil {
			return orchestrator.CloseOutcome{}, err
		}
		res, err := run(ctx, handlers.CloseRequest{WorkbenchID: workbenchID, SessionID: sessionID, Live: live, LiveNow: liveNow})
		if err != nil {
			return orchestrator.CloseOutcome{}, err
		}
		out := orchestrator.CloseOutcome{Summary: res.Summary}
		for _, k := range res.Kept {
			why := sessioncleanup.ReasonPhrase(k.Reason)
			if why == "" {
				why = "could not be removed"
			}
			out.Kept = append(out.Kept, fmt.Sprintf("%s %s: %s", k.Kind, k.Name, why))
		}
		return out, nil
	}
}

// notifySessionClosed tells the running hub a session's row is gone
// (hub.OpSessionClosed, relayed to the Desktop's watch). Best effort: no
// hub is an error the caller logs, and the Desktop's reload drops the row.
// The dial (dial, hub.DialContext in the daemon), the write and the
// answer's wait are all bounded by ctx's deadline.
func notifySessionClosed(ctx context.Context, dirOf func() (string, error),
	dial func(context.Context, string) (*hub.ControlClient, error), workbenchID, sessionID int64) error {
	dir, err := dirOf()
	if err != nil {
		return err
	}
	c, err := dial(ctx, dir)
	if err != nil {
		return err //nolint:wrapcheck // "hub: the hub is not running"
	}
	defer func() { _ = c.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(deadline); err != nil {
			return fmt.Errorf("hub: bounding session_closed: %w", err)
		}
	}
	a, err := c.Do(hub.ControlRequest{Op: hub.OpSessionClosed, WorkbenchID: workbenchID, SessionID: sessionID})
	if err != nil {
		return fmt.Errorf("hub: session_closed: %w", err)
	}
	if a.Error != "" {
		return fmt.Errorf("hub: session_closed refused: %s", a.Error)
	}
	return nil
}
