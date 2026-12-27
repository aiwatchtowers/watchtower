package daemon

import (
	"context"
	"errors"
	"time"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/sessionhost"
)

// agentAnalyticsBudget bounds one cycle: scanBudget for the scans and
// rollupBudget for the daily rollups, each split across the enabled
// workbenches, so a long scan never starves the rollup. The daemon is the
// importer (#849: `agents enable` no longer scans): a first backfill spreads
// over cycles, each resuming where the last stopped, then the phase only
// catches up new lines.
const (
	scanBudget           = 20 * time.Second
	rollupBudget         = 10 * time.Second
	agentAnalyticsBudget = scanBudget + rollupBudget
)

// Test seams: the Claude config directory, the scan and the daily rollup.
var (
	agentAnalyticsClaudeDir = agentlog.DefaultClaudeDir
	agentAnalyticsScan      = agentlog.Scan
	agentAnalyticsRollup    = agentreport.RollupDaily
)

// rollupState is a workbench's last daily rollup: the local day it ran,
// whether it left days to write (budget, the 14-day bound or an error), and
// whether the scan was still behind (a backfill) after it, so the cycle that
// finishes the backfill rolls up once more.
type rollupState struct {
	day        string
	pending    bool
	scanBehind bool
}

// localNow is the daemon's clock and zone for local days: llmNow and loc
// are test seams (nil = time.Now and time.Local).
func (d *Daemon) localNow() (time.Time, *time.Location) {
	now, loc := time.Now(), d.loc
	if d.llmNow != nil {
		now = d.llmNow()
	}
	if loc == nil {
		loc = time.Local
	}
	return now, loc
}

// phaseAgentAnalytics keeps agentlog.db current for every workbench with
// agent_analytics = 1. Inert (no pipeline_runs row) when none is enabled —
// gated by the workbench column, not a config key (FEAT-01 note) — and when
// agentlog.db did not open (logged once per daemon run). When the one-time
// move out of watchtower.db has not completed (the start's upgrade step
// failed), each cycle tries it again, as `agents scan` does, and scans once
// it succeeds; a failure skips the cycle (logged once per daemon run). Never
// a fallback to watchtower.db. After each workbench's scan it rolls the
// finished local days up into agent_log_daily (agentreport.RollupDaily) once
// per day, and again while a rollup is pending or the scan is behind; it is
// the only writer of agent_log_daily and agent_log_disk_snapshots
// (AGENTLOG-08).
func (d *Daemon) phaseAgentAnalytics(ctx context.Context) {
	if d.db == nil || ctx.Err() != nil {
		return
	}
	ids, err := d.db.AgentAnalyticsWorkbenchIDs()
	if err != nil {
		d.logger.Printf("agent analytics: listing workbenches: %v", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	if d.agentLog == nil {
		if d.agentLogSkipLogged.CompareAndSwap(false, true) {
			d.logger.Printf("agent analytics: agentlog.db is not open; skipped until the next start (%d workbench(es) enabled)", len(ids))
		}
		return
	}
	switch moved, err := d.agentLog.Moved(); {
	case err != nil:
		d.logger.Printf("agent analytics: %v; skipped", err)
		return
	case !moved:
		res, err := agentlogdb.MoveFromMain(ctx, d.db, d.agentLog, agentlogdb.MoveLockPath(d.agentLogPath))
		if err != nil {
			if d.agentLogMoveLogged.CompareAndSwap(false, true) {
				d.logger.Printf("%v (moving: %v); skipped, retried every cycle (%d workbench(es) enabled)", agentlogdb.ErrNotMoved, err, len(ids))
			}
			return
		}
		if res != nil {
			d.logger.Print(res)
		}
	}
	d.trackedPipelineRun("agent-analytics", func() pipelineRunStats {
		var items int
		var errs []error
		scanPer := scanBudget / time.Duration(len(ids))
		rollupPer := rollupBudget / time.Duration(len(ids))
		for _, id := range ids {
			res, err := agentAnalyticsScan(ctx, d.db, d.agentLog, id, d.analyticsOptions(scanPer))
			if err != nil {
				if isBenignShutdownErr(ctx, err) {
					break
				}
				d.logger.Printf("agent analytics: workbench %d: %v", id, err)
				errs = append(errs, err)
			}
			if res != nil { // a failed progress write still returns what the scan did
				items += res.EventsWritten
				if res.FailedFiles > 0 {
					d.logger.Printf("agent analytics: workbench %d: %d file(s) failed, retrying next cycle; first: %v", id, res.FailedFiles, res.FirstFailure)
				}
				if res.CodexUsageMismatch > 0 {
					d.logger.Printf("agent analytics: workbench %d: %d codex token line(s) with negative fresh input", id, res.CodexUsageMismatch)
				}
				if res.Incomplete {
					d.logger.Printf("agent analytics: workbench %d: cycle budget reached, continuing next cycle", id)
				}
			}
			if err := d.rollupAgentDays(ctx, id, res != nil && res.Incomplete, rollupPer); err != nil {
				if isBenignShutdownErr(ctx, err) {
					break
				}
				d.logger.Printf("agent analytics: workbench %d: daily rollup: %v", id, err)
				errs = append(errs, err)
			}
		}
		return pipelineRunStats{items: items, err: errors.Join(errs...)}
	})
}

// rollupAgentDays runs the daily rollup of workbench id when it has not run
// today, the last one was pending, or the scan was behind after it; behind
// is whether this cycle's scan stopped short. The rollup reads only
// committed events, so a scan that failed still leaves a correct day.
func (d *Daemon) rollupAgentDays(ctx context.Context, id int64, behind bool, budget time.Duration) error {
	now, loc := d.localNow()
	today := now.In(loc).Format(time.DateOnly)
	d.rollupMu.Lock()
	st := d.lastRollup[id]
	d.rollupMu.Unlock()
	if st.day == today && !st.pending && !st.scanBehind {
		d.setRollupState(id, rollupState{day: st.day, scanBehind: behind})
		return nil
	}
	folder := ""
	if wb, err := d.db.GetWorkbench(id); err != nil {
		d.logger.Printf("agent analytics: workbench %d: no folder for the disk snapshot: %v", id, err)
	} else {
		folder = wb.FolderPath
	}
	res, err := agentAnalyticsRollup(ctx, d.agentLog, id, folder, now, loc, budget)
	d.setRollupState(id, rollupState{day: today, pending: res.Pending || err != nil, scanBehind: behind})
	if err != nil {
		return err
	}
	if res.Pending {
		d.logger.Printf("agent analytics: workbench %d: daily rollup wrote %d day(s), continuing next cycle", id, res.DaysWritten)
	}
	return nil
}

func (d *Daemon) setRollupState(id int64, st rollupState) {
	d.rollupMu.Lock()
	defer d.rollupMu.Unlock()
	if d.lastRollup == nil {
		d.lastRollup = map[int64]rollupState{}
	}
	d.lastRollup[id] = st
}

// analyticsOptions is one workbench's scan: the environment and the live rows
// are for the agents whose conversations are pulled from their CLI
// (agentlog.AnalyticsPuller).
func (d *Daemon) analyticsOptions(budget time.Duration) agentlog.Options {
	o := agentlog.Options{ClaudeDir: agentAnalyticsClaudeDir(), Budget: budget, Env: d.sessionEnv()}
	if d.config != nil {
		o.LiveRows = sessionhost.LiveRows(d.config.DBPath())
	}
	return o
}
