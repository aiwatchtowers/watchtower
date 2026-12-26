package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/coach"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/prompts"
	"watchtower/internal/tuning"
)

// tuningDeps fills the tuning session's readers (spec 2026-11-03-tuning-chat-design
// §4.2) with the CLI's own: the agent report and session of `agents report`,
// `usage llm`'s report, the prompt store, and the coach's environment — the
// same home folders and git reader (coachRepoState) a CLI Accept uses, so the
// MCP child and `coach accept` read a repository file's state alike. It runs
// no git itself (COACH-01: TestCOACH01_NoGitWrites). Each report read uses
// its tool's own database handle — the one the MCP server opened, `--db-path`
// included — and opens the agent analytics file beside the path that
// handle was opened from (mcpDBPath), not beside SQLite's resolved file.
func tuningDeps(cfg *config.Config) tuning.Deps {
	now := func() time.Time { return time.Now().UTC() }
	alPath := func() string { return agentlogdb.PathFor(mcpDBPath(cfg)) }
	return tuning.Deps{
		Store: func(d *db.DB) *prompts.Store { return prompts.New(d, nil) },
		AgentReport: func(_ context.Context, d *db.DB, wb int64, days int, agent string) (any, error) {
			t := now()
			var since time.Time
			if days > 0 {
				since = t.AddDate(0, 0, -days)
			}
			ov, _, err := agentsReportOn(cfg, d, alPath(), wb, since, t, "", agent)
			if err != nil {
				return nil, err
			}
			return ov, nil
		},
		AgentSession: func(_ context.Context, d *db.DB, wb int64, uuid string) (any, error) {
			_, det, err := agentsReportOn(cfg, d, alPath(), wb, time.Time{}, now(), uuid, agentreport.AgentAll)
			if errors.Is(err, agentreport.ErrSessionNotFound) {
				return nil, fmt.Errorf("%w: %w", tuning.ErrNotFound, err)
			}
			if err != nil {
				return nil, err
			}
			return det, nil
		},
		LLMUsage: func(ctx context.Context, period string) (any, error) {
			since, err := usageLLMSince(period, now())
			if err != nil {
				return nil, err
			}
			return buildUsageLLMReport(ctx, cfg, period, since)
		},
		Now: now,
		CoachEnv: func() coach.Env {
			home, _ := coachHome() // empty: the tuning tools refuse with "no home folder"
			return coach.Env{Home: home, CodexHome: coach.CodexHomeFromEnv(), Getenv: os.Getenv,
				LoginEnv: coachLoginEnv, RepoState: coachRepoState()}
		},
	}
}
