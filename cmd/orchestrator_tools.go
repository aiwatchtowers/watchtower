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
	"watchtower/internal/ownerlines"
	"watchtower/internal/prompts"
	"watchtower/internal/sessioncleanup"
	"watchtower/internal/sessionstart"
	"watchtower/internal/watchman"
	"watchtower/internal/watchmanact"
	"watchtower/internal/workbenchgit"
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
	// learner's wake writes its warnings to stderr.
	quiet := &cobra.Command{}
	quiet.SetErr(os.Stderr)
	// close_session's cleanup is the phone close's (spec 2026-12-13 §3.6).
	closing := closeToolDeps(cfg, database, portOf, log.New(os.Stderr, "", log.LstdFlags))
	run := closing.Run
	labelParked := rememberNotParked(func(ctx context.Context, text string) (bool, string, error) {
		return watchmanact.LabelParked(watchman.NewLLMLabeler(watchmanGeneratorFactory(cfg), prompts.New(database, nil)))(ctx, text)
	})
	return orchestrator.ToolDeps{
		Replies: sessionReplyList(database),
		// A check-in's start and its answer gate, by the twin's own rules.
		StartTarget: func(ctx context.Context, workbenchID, targetID int64, runs func() error) (int64, error) {
			start, _, startIn := watchmanStarts(portOf())
			return watchmanact.StartForCheckin(ctx, watchmanact.TwinDeps{
				DB: database, StartSession: start, StartSessionIn: startIn, CheckAgent: portOf().CheckWatchmanStart, Clock: time.Now,
				Live: run,
				LiveForTarget: func(ctx context.Context, target, except int64) ([]int64, error) {
					return watchmanact.TargetLive(ctx, database, run, target, except)
				},
			}, workbenchID, targetID, runs)
		},
		AskParked: func(ctx context.Context, askID int64, answer string) (string, bool, error) {
			return watchmanact.AskParkedForCheckin(ctx, watchmanact.AskGateDeps{DB: database, Parked: labelParked}, askID, answer)
		},
		Workspace:   cfg.WorkspaceDir(),
		WakeLearner: func() { watchmanLearnerWake(quiet, cfg) },
		// A goal undo's cleared chats: their file folders go after its commit
		// (#3014 F1).
		ChatsGone: func(ids []int64) { removeChatFolders(cfg, ids, os.Stderr) },
		Run:       run,
		Activity:  sessionActivity(database, os.Stderr),
		Start: func(ctx context.Context, r orchestrator.StartRequest) (orchestrator.StartResult, error) {
			// The Watchman chat's model starts it: Watchman's start.
			res, err := portOf().Start(sessionstart.WithWatchmanStart(ctx), orchestratorStartRequest(r))
			return orchestrator.StartResult{SessionID: res.SessionID, State: res.State}, err
		},
		StartIn: func(ctx context.Context, p watchmanact.StartPlace) (int64, error) {
			_, _, startIn := watchmanStarts(portOf())
			return startIn(ctx, p)
		},
		Stop: closing.Stop,
		CheckFolder: func(ctx context.Context, wb, folderID int64, sub bool) error {
			return sessionstart.CheckFolder(ctx, database, wb, folderID, sub) //nolint:wrapcheck // a Refusal naming the folder
		},
		CheckAgent: func(ctx context.Context, agent string) error {
			return portOf().CheckWatchmanStart(ctx, agent) //nolint:wrapcheck // a Refusal naming the agent
		},
		Answer: func(ctx context.Context, r askanswer.AnswerRequest) (askanswer.Result, error) {
			// A fresh Answerer per call, with no held store: a line it holds
			// dies with it, and the tool queues it as a chat message instead.
			return askanswer.New(askanswer.Deps{DB: database, Sessions: portOf()}).Answer(ctx, r) //nolint:wrapcheck // the tool names the ask
		},
		SaveLines:       closing.SaveLines,
		CloseReady:      closing.CloseReady,
		Close:           closing.Close,
		NotifyClosed:    closing.NotifyClosed,
		RemoveFolder:    closing.RemoveFolder,
		WakeMessages:    func() { wakeSessionMessages(cfg) },
		WakeAutomations: func() { _, _ = wakeAutomations(cfg) },
		RunGh:           watchmanact.GroupRun,
		Now:             time.Now,
	}
}

// ownerLinesReader reads and keeps what the owner wrote in the sessions
// Watchman covers. runs is the session port's list: it only dials a host that
// runs. nil = which sessions run is not known.
func ownerLinesReader(database *db.DB, runs func(context.Context) (map[int64]time.Time, error), opts ...ownerlines.SourceOption) *ownerlines.Reader {
	var live ownerlines.Live
	if runs != nil {
		live = func(ctx context.Context) (map[int64]bool, error) { return sessioncleanup.LiveRows(runs(ctx)) }
	}
	return ownerlines.New(database, ownerlines.NewSource(database, sessionFeedEnv(), opts...), live, time.Now)
}

// closeToolDeps is what a session's close runs on, close_session's and the
// twin's after a merge (orchestrator.CloseUnattended): the session port, the
// checks, the cleanup (its log on logger) and the notice to the hub.
func closeToolDeps(cfg *config.Config, database *db.DB, portOf func() *sessionstart.Port, logger *log.Logger) orchestrator.ToolDeps {
	runs := func(ctx context.Context) (map[int64]time.Time, error) { return portOf().Runs(ctx) }
	return orchestrator.ToolDeps{
		Run: func(ctx context.Context, sessionID int64) (askanswer.LiveRun, bool, error) {
			// The dial-only list first: a read never starts a session host.
			live, err := sessioncleanup.LiveRows(runs(ctx))
			if err != nil || !live[sessionID] {
				return askanswer.LiveRun{}, false, err
			}
			return portOf().Live(ctx, sessionID)
		},
		Stop: func(ctx context.Context, sessionID int64, launch uint64) error {
			_, stop, _ := watchmanStarts(portOf())
			return stop(ctx, sessionID, launch)
		},
		SaveLines:  ownerLinesReader(database, runs).SaveForClose,
		CloseReady: orchestratorCloseReady(database, runs),
		Close:      orchestratorClose(database, logger, closeCleanupLock(cfg.DBPath(), cleanupLockWait), runs),
		NotifyClosed: func(ctx context.Context, workbenchID, sessionID int64) error {
			return notifySessionClosed(ctx, hubWriteDir, hub.DialContext, workbenchID, sessionID)
		},
		RemoveFolder: func(ctx context.Context, sessionID int64) error {
			return portOf().RemoveSessionFolder(ctx, sessionID)
		},
		Now: time.Now,
	}
}

// rememberNotParked asks label once for a text it did not park: an answer is
// checked when it is proposed, under the lock and before the write, and only
// the first check pays for the model. A park or a failure is asked again.
func rememberNotParked(label func(context.Context, string) (bool, string, error)) func(context.Context, string) (bool, string, error) {
	var passed sync.Map
	return func(ctx context.Context, text string) (bool, string, error) {
		if reason, ok := passed.Load(text); ok {
			return false, reason.(string), nil
		}
		parked, reason, err := label(ctx, text)
		if err == nil && !parked {
			passed.Store(text, reason)
		}
		return parked, reason, err
	}
}

// orchestratorStartRequest is the chat's start as the session port's request. The
// chat's model wrote its brief.
func orchestratorStartRequest(r orchestrator.StartRequest) handlers.StartRequest {
	req := handlers.StartRequest{Workbench: r.WorkbenchID, Brief: r.Brief, BriefByOthers: true, Agent: r.Agent, FolderID: r.FolderID,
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
// another live session (or a run restarted meanwhile) works in is kept. Each
// read asks the close's own guard after the list (orchestrator.CloseGuard): the
// list may take seconds, and the guard is the last word before a removal. A
// list that fails runs nothing. Kept items come back in the owner's words.
func orchestratorClose(database *db.DB, logger *log.Logger, lock func(context.Context, string) (func(), error),
	runs func(context.Context) (map[int64]time.Time, error)) func(context.Context, int64, int64) (orchestrator.CloseOutcome, error) {
	run := daemonSessionClose(database, logger, lock)
	return func(ctx context.Context, workbenchID, sessionID int64) (orchestrator.CloseOutcome, error) {
		guard := ctx // the guard's own; the cleanup may ask on another context
		// A close whose session was taken back meanwhile removes nothing more.
		liveNow := func(ctx context.Context) ([]int64, error) {
			live, err := liveSessionIDs(ctx, runs)
			if err != nil {
				return nil, err
			}
			if err := orchestrator.CloseGuard(guard); err != nil {
				return nil, err //nolint:wrapcheck // says why
			}
			return live, nil
		}
		live, err := liveNow(ctx)
		if err != nil {
			return orchestrator.CloseOutcome{}, err
		}
		if workbenchgit.IsUnattendedCheckout(ctx) { // a check-in's close: no repository hook runs (PROJ-18)
			ctx = sessioncleanup.WithUnattendedWrites(ctx)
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

// orchestratorCloseReady is a check-in's look before close_session stops
// anything (spec 2026-12-29-watchman-manager D17): the session's leaf is
// done and merged, and the cleanup after the stop would lose and keep
// nothing (sessioncleanup.CloseChecks, over the host's live sessions). It
// only reads; any failure is a refusal. close_session asks it again once the
// agent is stopped, for what changed between the first look and the stop.
func orchestratorCloseReady(database *db.DB, runs func(context.Context) (map[int64]time.Time, error)) func(context.Context, int64, int64) error {
	return func(ctx context.Context, workbenchID, sessionID int64) error {
		ctx, cancel := context.WithTimeout(ctx, sessionCloseTimeout)
		defer cancel()
		live, err := liveSessionIDs(ctx, runs)
		if err != nil {
			return err
		}
		return sessioncleanup.CloseChecks(ctx, database, cleanupDeps(database), //nolint:wrapcheck // says what holds the close
			sessioncleanup.Request{WorkbenchID: workbenchID, SessionID: sessionID, LiveSessions: live})
	}
}

// liveSessionIDs are the sessions the session host lists as running.
func liveSessionIDs(ctx context.Context, runs func(context.Context) (map[int64]time.Time, error)) ([]int64, error) {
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
