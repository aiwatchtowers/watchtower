package cmd

import (
	"context"
	"os"

	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/sessionstart"
)

// launchBriefSnapshot is the first line of a brief handed over in a file: the
// agent keeps that text in its context, past a compaction too, so it must not
// read as the current state.
const launchBriefSnapshot = "Watchtower wrote this brief when this session was last started or resumed: a snapshot, not the current state. " +
	"Read the current state with the watchtower-workbench tools (workbench_board, list_comments, list_asks, get_agent_instructions)."

// launchBrief is sessionstart.Deps.Brief, for both launch paths: the brief
// the SessionStart hook prints (workbenchBriefFrom), for an agent that has no
// such hook. The session comes from r, never from this process's environment,
// which is the launcher's. A brief that cannot be built is the hook's
// one-line "unavailable" one; it never fails the launch.
func launchBrief(cfg *config.Config) func(context.Context, *db.DB, sessionstart.BriefRequest) string {
	return func(ctx context.Context, database *db.DB, r sessionstart.BriefRequest) string {
		source := "startup"
		if r.Resume {
			source = "resume"
		}
		return launchBriefSnapshot + "\n" + workbenchBriefFrom(ctx, database, r.Workbench,
			briefReader{agent: r.Agent, source: source, row: r.Row}, os.Stderr, driftCacheDir(cfg))
	}
}
