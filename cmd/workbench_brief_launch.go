package cmd

import (
	"context"
	"os"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/sessionstart"
)

// launchBriefHead starts a brief handed over in a file. The agent keeps that
// text in its context, past a compaction too, and the file can outlive the
// launch it was written for: it must not read as the current state.
const launchBriefHead = "Watchtower wrote this brief for a start or resume of this session: a snapshot as of then, not the current state. " +
	"Read the current state with the watchtower-workbench tools (workbench_board, list_comments, list_asks). " +
	"The owner's instructions here are as of then too; they refresh when the session is started or resumed again.\n" +
	"Recent source activity (Slack, Jira, Confluence) is not included: use search_knowledge."

// launchBriefBudget bounds the slow parts of a launch brief, which a start
// waits for: git, the channel counts and the folder lookups. A drift check cut
// short says so. The board, comments and asks are plain local reads outside it.
const launchBriefBudget = 2 * time.Second

// launchBriefContext is the budget's context; a seam for tests.
var launchBriefContext = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, launchBriefBudget)
}

// launchBrief is sessionstart.Deps.Brief, for both launch paths: the brief
// the SessionStart hook prints (workbenchBriefFrom) without the text of synced
// sources, which stays out of files, for an agent that has no such hook. The
// session comes from r, never from this process's environment, which is the
// launcher's. A brief that cannot be built is the hook's one-line
// "unavailable" one; it never fails the launch.
func launchBrief(cfg *config.Config) func(context.Context, *db.DB, sessionstart.BriefRequest) func() string {
	return func(ctx context.Context, database *db.DB, r sessionstart.BriefRequest) func() string {
		ctx, cancel := launchBriefContext(ctx)
		defer cancel()
		text := workbenchBriefFrom(ctx, database, r.Workbench,
			briefReader{agent: r.Agent, source: "startup", row: r.Row, noSynced: true}, os.Stderr, driftCacheDir(cfg))
		return func() string { return launchBriefHead + "\n" + text() }
	}
}
