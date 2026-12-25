package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentlog"
	"watchtower/internal/agentlogdb"
	"watchtower/internal/agentreport"
	"watchtower/internal/config"
	"watchtower/internal/db"
	// Every session agent is registered before the flags below name them.
	_ "watchtower/internal/harness/all"
	"watchtower/internal/sessionhost"
)

var agentsCmd = &cobra.Command{Use: "agents", Short: "Analytics of the coding-agent sessions run in a workbench"}

var (
	flagAgentsSince     string
	flagAgentsDays      int
	flagAgentsSession   string
	flagAgentsWorkbench int64
	flagAgentsJSON      bool
	flagAgentsAgent     string
	flagAgentsBy        string
	// agentsClaudeDir is a test seam; ~/.claude, never CLAUDE_CONFIG_DIR.
	agentsClaudeDir = agentlog.DefaultClaudeDir
	// agentsHistoryNow is `agents history`'s clock, a test seam.
	agentsHistoryNow = time.Now
	// agentsHistoryZone is the zone of its days, weeks and months, a test seam.
	agentsHistoryZone = func() *time.Location { return time.Local }
)

func init() {
	for _, c := range []*cobra.Command{
		{Use: "enable", Short: "Turn analytics on for a workbench; the daemon loads its history", RunE: runAgentsEnable},
		{Use: "disable", Short: "Turn analytics off (stored metrics stay)", RunE: runAgentsDisable},
		{Use: "scan", Short: "Read new transcript lines into the analytics tables", RunE: runAgentsScan},
		{Use: "stats", Short: "Totals for a workbench's agent sessions", RunE: runAgentsStats},
	} {
		c.Flags().Int64Var(&flagAgentsWorkbench, "workbench", 0, "workbench id")
		c.Flags().BoolVar(&flagAgentsJSON, "json", false, "print JSON")
		_ = c.MarkFlagRequired("workbench")
		agentsCmd.AddCommand(c)
	}
	report := &cobra.Command{Use: "report", Short: "Time, cost and hints for a workbench's agent sessions", RunE: runAgentsReport}
	report.Flags().Int64Var(&flagAgentsWorkbench, "workbench", 0, "workbench id")
	report.Flags().BoolVar(&flagAgentsJSON, "json", false, "print JSON")
	report.Flags().StringVar(&flagAgentsSince, "since", "", "first day of the period (YYYY-MM-DD, UTC)")
	report.Flags().IntVar(&flagAgentsDays, "days", 7, "period length in days (0 = all)")
	report.Flags().StringVar(&flagAgentsSession, "session", "", "one session's drill-down")
	report.Flags().StringVar(&flagAgentsAgent, "agent", agentreport.AgentAll, "the agent's sessions only: "+agentreport.AgentChoices())
	report.MarkFlagsMutuallyExclusive("since", "days")
	_ = report.MarkFlagRequired("workbench")
	agentsCmd.AddCommand(report)
	history := &cobra.Command{Use: "history", Short: "Agent spend per day, week or month, with the tuning markers", RunE: runAgentsHistory}
	history.Flags().Int64Var(&flagAgentsWorkbench, "workbench", 0, "workbench id (0 = every workbench)")
	history.Flags().StringVar(&flagAgentsBy, "by", "", "bucket: day (30), week (26, from Monday) or month (12)")
	history.Flags().StringVar(&flagAgentsAgent, "agent", agentreport.AgentAll, "the agent's sessions only: "+agentreport.AgentChoices())
	history.Flags().BoolVar(&flagAgentsJSON, "json", false, "print JSON")
	_ = history.MarkFlagRequired("by")
	agentsCmd.AddCommand(history)
	rootCmd.AddCommand(agentsCmd)
}

// openAgentsDBs opens the workspace's watchtower.db and the agentlog.db
// beside it, and returns agentlog.db's path. An agentlog.db that fails to
// open is the command's error: analytics never fall back to watchtower.db.
func openAgentsDBs(cfg *config.Config) (*db.DB, *agentlogdb.DB, string, error) {
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, "", fmt.Errorf("opening database: %w", err)
	}
	path := agentlogdb.PathFor(cfg.DBPath())
	al, err := agentlogdb.Open(path)
	if err != nil {
		database.Close()
		return nil, nil, "", err
	}
	return database, al, path, nil
}

// moveAgentLogRows runs the one-time move of the analytics rows out of
// watchtower.db (#849) for the writing agents commands, so a CLI-only
// install moves too. report and stats never call it: the Desktop polls
// report, which must neither start a copy nor write watchtower.db. A move
// that did something prints its counts on stderr.
func moveAgentLogRows(cmd *cobra.Command, database *db.DB, al *agentlogdb.DB, path string) error {
	res, err := agentlogdb.MoveFromMain(cmd.Context(), database, al, agentlogdb.MoveLockPath(path))
	if err != nil {
		return fmt.Errorf("moving agent analytics out of watchtower.db: %w", err)
	}
	if res != nil {
		fmt.Fprintln(cmd.ErrOrStderr(), res)
	}
	return nil
}

// agentsEnableJSON is `agents enable --json` (keys pinned by
// TestAgentsEnable_ReturnsWithoutScanning).
type agentsEnableJSON struct {
	WorkbenchID  int64                   `json:"workbench_id"`
	Enabled      bool                    `json:"enabled"`
	Import       agentreport.ImportState `json:"import"`
	DaemonNudged bool                    `json:"daemon_nudged"` // false: no daemon running, or the signal failed
}

// runAgentsEnable turns analytics on and returns at once (#849): the daemon
// imports the history (FEAT-03 exception, ask #153 as amended in ask #350),
// nudged here to start a cycle now; without a running daemon the import
// starts when it does.
func runAgentsEnable(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, al, path, err := openAgentsDBs(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	defer al.Close()
	if err := enableAgentAnalytics(cmd, database, al, path, flagAgentsWorkbench); err != nil {
		return err
	}
	nudged := nudgeDaemon(cmd, cfg)
	progress, err := al.ImportProgress(flagAgentsWorkbench)
	if err != nil {
		return err
	}
	imp := agentreport.ImportStateOf(progress)
	if flagAgentsJSON {
		return writeJSON(cmd.OutOrStdout(), agentsEnableJSON{WorkbenchID: flagAgentsWorkbench, Enabled: true, Import: imp, DaemonNudged: nudged})
	}
	next := "the daemon loads its history in the background"
	if !nudged {
		next = "start the daemon to load the history"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Agent analytics is on for workbench %d; %s (%s, %d files so far).\n",
		flagAgentsWorkbench, next, importStateText(imp.State), imp.FilesStored)
	return nil
}

// enableAgentAnalytics turns analytics on for a workbench and runs the
// one-time move of the analytics rows out of watchtower.db (#849); the daemon
// imports the history.
func enableAgentAnalytics(cmd *cobra.Command, database *db.DB, al *agentlogdb.DB, alPath string, workbenchID int64) error {
	if err := database.SetWorkbenchAgentAnalytics(workbenchID, true); err != nil {
		return err
	}
	if err := moveAgentLogRows(cmd, database, al, alPath); err != nil {
		return fmt.Errorf("%w; analytics stays on for workbench %d and the move retries on the next daemon start or agents scan",
			err, workbenchID)
	}
	return nil
}

// importStateText is an agentreport.ImportState token for the human line.
func importStateText(state string) string {
	switch state {
	case "loading":
		return "loading history"
	case "done":
		return "history loaded"
	case "not_started":
		return "not started"
	}
	return state
}

// nudgeDaemon asks a running daemon to start a sync cycle now and reports
// whether one was signalled. No daemon is fine (it imports when it starts);
// any other failure is only a warning on stderr: analytics is on either way.
func nudgeDaemon(cmd *cobra.Command, cfg *config.Config) bool {
	pid, err := signalSyncNow(cfg)
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: the daemon was not asked to start the import now: %v\n", err)
	}
	return err == nil && pid != 0
}

func runAgentsDisable(cmd *cobra.Command, _ []string) error {
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := database.SetWorkbenchAgentAnalytics(flagAgentsWorkbench, false); err != nil {
		return err
	}
	fmt.Fprintf(cmd.OutOrStdout(), "Agent analytics is off for workbench %d; stored metrics stay.\n", flagAgentsWorkbench)
	return nil
}

func runAgentsScan(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, al, path, err := openAgentsDBs(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	defer al.Close()
	on, err := database.WorkbenchAgentAnalytics(flagAgentsWorkbench)
	if err != nil {
		return err
	}
	if !on {
		return errors.New("agent analytics is off for this workbench (watchtower agents enable --workbench N)")
	}
	if err := moveAgentLogRows(cmd, database, al, path); err != nil {
		return err
	}
	return printAgentsScan(cmd, cfg, database, al)
}

func printAgentsScan(cmd *cobra.Command, cfg *config.Config, database *db.DB, al *agentlogdb.DB) error {
	res, err := agentlog.Scan(cmd.Context(), database, al, flagAgentsWorkbench, agentlog.Options{ClaudeDir: agentsClaudeDir(),
		Env: agentsEnv(cfg), LiveRows: sessionhost.LiveRows(cfg.DBPath())})
	if err != nil {
		if res != nil && res.FailedFiles > 0 { // a failed progress write still returns what the scan did
			fmt.Fprintf(cmd.ErrOrStderr(), "%d files failed (retried next scan); first: %v\n", res.FailedFiles, res.FirstFailure)
		}
		return err
	}
	if flagAgentsJSON {
		return writeJSON(cmd.OutOrStdout(), res)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%d sessions, %d files read, %d unchanged, %d events written",
		res.Sessions, res.FilesScanned, res.FilesSkipped, res.EventsWritten)
	if n := len(res.UnknownRecords); n > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), ", %d unknown record types", n)
	}
	if res.FailedFiles > 0 {
		fmt.Fprintf(cmd.OutOrStdout(), ", %d files failed (retried next scan)", res.FailedFiles)
	}
	fmt.Fprintln(cmd.OutOrStdout())
	return nil
}

type agentsStatsJSON struct {
	WorkbenchID int64 `json:"workbench_id"`
	Enabled     bool  `json:"enabled"`
	*agentlogdb.AgentLogStats
}

func runAgentsStats(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, al, _, err := openAgentsDBs(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	defer al.Close()
	on, err := database.WorkbenchAgentAnalytics(flagAgentsWorkbench)
	if err != nil {
		return err
	}
	st, err := al.AgentLogStats(flagAgentsWorkbench)
	if err != nil {
		return err
	}
	if flagAgentsJSON {
		return writeJSON(cmd.OutOrStdout(), agentsStatsJSON{WorkbenchID: flagAgentsWorkbench, Enabled: on, AgentLogStats: st})
	}
	fmt.Fprintf(cmd.OutOrStdout(), "%d sessions · $%.2f (Claude Code reports $%.2f) · %d owner turns\n",
		st.Sessions, st.CostUSD, st.ReportedCostUSD, st.OwnerTurns)
	return nil
}

func runAgentsReport(cmd *cobra.Command, _ []string) error {
	if !agentreport.ValidAgent(flagAgentsAgent) {
		return fmt.Errorf("--agent must be %s", agentreport.AgentChoices())
	}
	now := time.Now().UTC()
	var since time.Time
	switch {
	case flagAgentsSince != "":
		d, err := time.Parse("2006-01-02", flagAgentsSince)
		if err != nil {
			return fmt.Errorf("--since must be YYYY-MM-DD: %w", err)
		}
		since = d
	case flagAgentsDays < 0:
		return errors.New("--days must not be negative")
	case flagAgentsDays > 0:
		since = now.AddDate(0, 0, -flagAgentsDays)
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	// Only the JSON carries the spend block; the plain text never prints it.
	ov, det, err := agentsReportValue(cfg, flagAgentsWorkbench, since, now, flagAgentsSession, flagAgentsAgent, flagAgentsJSON)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if det != nil {
		if flagAgentsJSON {
			return writeJSON(out, det)
		}
		if det.NoData {
			fmt.Fprintf(out, "%s · no imported data\n", det.Session.UUID)
			return nil
		}
		fmt.Fprintf(out, "%s · $%.2f · active %s\n", det.Session.UUID, det.Session.CostUSD, reportDur(det.Time.ActiveMS))
		printReportTime(out, det.Time)
		printTokensNotes(out, []agentreport.SessionRow{det.Session})
		printReportHints(out, det.Hints)
		return nil
	}
	if flagAgentsJSON {
		return writeJSON(out, ov)
	}
	fmt.Fprintf(out, "%d sessions · $%.2f · active %s · away %s\n", ov.Totals.Sessions, ov.Totals.CostUSD,
		reportDur(ov.Totals.ActiveMS), reportDur(ov.Totals.AwayMS))
	printReportTime(out, ov.Time)
	printTokensNotes(out, ov.Sessions)
	printReportHints(out, ov.Hints)
	return nil
}

// runAgentsHistory prints the agents' spend per bucket in the local zone.
// It reads only: no move of the analytics rows, no rollup (the daemon
// writes the daily tables), so a finished day the daemon has not rolled up
// yet shows as empty until it does.
func runAgentsHistory(cmd *cobra.Command, _ []string) error {
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return err
	}
	database, al, _, err := openAgentsDBs(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	defer al.Close()
	h, err := agentreport.BuildHistory(database, al, flagAgentsWorkbench, flagAgentsBy, flagAgentsAgent, agentsHistoryNow(), agentsHistoryZone())
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if flagAgentsJSON {
		return writeJSON(out, h)
	}
	for _, b := range h.Buckets {
		c := b.Cost
		fmt.Fprintf(out, "%s  %d sessions  $%.2f", b.Start, b.Sessions, c.Work+c.Instructions+c.Tooling+c.Output+c.NotMeasured)
		if b.OwnAIUSD != nil {
			fmt.Fprintf(out, "  own AI $%.2f", *b.OwnAIUSD)
		}
		fmt.Fprintln(out)
	}
	return nil
}

// agentsReportValue is `agents report`'s value: one session's detail when
// session is set, else the workbench's overview from since (zero = the whole
// retention) for agent (agentreport.AgentAll or an agent kind), over the
// workspace's database; spend says whether the overview gets its spend block (AddSpend).
func agentsReportValue(cfg *config.Config, wb int64, since, now time.Time, session, agent string, spend bool) (*agentreport.Overview, *agentreport.SessionDetail, error) {
	database, al, _, err := openAgentsDBs(cfg)
	if err != nil {
		return nil, nil, err
	}
	defer database.Close()
	defer al.Close()
	return agentsReportFrom(cfg, database, al, wb, since, now, session, agent, spend)
}

// agentsReportOn is agentsReportValue over database — a handle the caller
// already holds, opened from any path (`mcp --db-path`) — and the agent
// analytics file at alPath, which the caller derives from the same logical
// path it opened (agentlogdb.PathFor), as `agents report` does from the
// configured one. The tuning session's report reads (tuningDeps) call it
// with their tool's own database, so both read the same JSON from the same
// files. It always adds the spend block: get_agent_report returns every
// section, spend included, when none is asked.
func agentsReportOn(cfg *config.Config, database *db.DB, alPath string, wb int64, since, now time.Time, session, agent string) (*agentreport.Overview, *agentreport.SessionDetail, error) {
	al, err := agentlogdb.Open(alPath)
	if err != nil {
		return nil, nil, err
	}
	defer al.Close()
	return agentsReportFrom(cfg, database, al, wb, since, now, session, agent, true)
}

// agentsReportFrom builds the report; spend adds the overview's spend block,
// whose reads (8 weeks of events, every workbench's cost, llm_calls) only the
// paths that emit it pay for, and whose failure only they see.
func agentsReportFrom(cfg *config.Config, database *db.DB, al *agentlogdb.DB, wb int64, since, now time.Time, session, agent string, spend bool) (*agentreport.Overview, *agentreport.SessionDetail, error) {
	lang := agentreport.LangOf(cfg.Digest.Language)
	if session != "" {
		det, err := agentreport.BuildSession(database, al, wb, session, now, lang)
		return nil, det, err
	}
	ov, err := agentreport.BuildOverview(database, al, wb, since, now, lang, agent)
	if err != nil {
		return nil, nil, err
	}
	if !spend {
		return ov, nil, nil
	}
	// The spend block is the report's own (the coach's overviews skip it);
	// its weeks and the own-AI cutoff follow the owner's local midnight.
	if err := ov.AddSpend(context.Background(), database, al, since, now, time.Local); err != nil {
		return nil, nil, err
	}
	return ov, nil, nil
}

func reportDur(ms int64) string {
	return (time.Duration(ms) * time.Millisecond).Round(time.Second).String()
}

func printReportTime(w io.Writer, t agentreport.TimeSplit) {
	fmt.Fprintf(w, "model %s · tools %s · background %s · owner %s · away %s\n",
		reportDur(t.ModelMS), reportDur(t.Tools.Total()),
		reportDur(t.BackgroundMS), reportDur(t.OwnerMS), reportDur(t.AwayMS))
}

// printTokensNotes prints each distinct TokensNote of rows once, so the text
// report says what the JSON's tokens_note does: a session whose agent
// reports no token counts shows zero tokens without them being measured.
func printTokensNotes(w io.Writer, rows []agentreport.SessionRow) {
	seen := map[string]bool{}
	for _, r := range rows {
		if r.TokensNote != "" && !seen[r.TokensNote] {
			seen[r.TokensNote] = true
			fmt.Fprintf(w, "note: %s\n", r.TokensNote)
		}
	}
}

func printReportHints(w io.Writer, hints []agentreport.Hint) {
	for _, h := range hints[:min(3, len(hints))] {
		fmt.Fprintf(w, "- %s\n  → %s\n", h.Finding, h.Action)
	}
}
