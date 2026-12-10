package cmd

import (
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/db"
	"watchtower/internal/watchmangoal"
)

var (
	watchmanProgressFlagWorkbench int64
	watchmanProgressFlagSession   int64
	watchmanProgressFlagJSON      bool
)

// watchmanProgressClock is the command's clock; its location is the owner's
// day.
var watchmanProgressClock = time.Now

func init() {
	c := &cobra.Command{
		Use:   "progress",
		Short: "Show how far a session's target is: its tasks, review rounds and today's events",
		Args:  cobra.NoArgs,
		RunE:  runWatchmanProgress,
	}
	c.Flags().Int64Var(&watchmanProgressFlagWorkbench, workbenchFlag, 0, "workbench id")
	c.Flags().Int64Var(&watchmanProgressFlagSession, "session", 0, "terminal session id")
	c.Flags().BoolVar(&watchmanProgressFlagJSON, "json", false, "print JSON")
	watchmanCmd.AddCommand(c)
}

// watchmanProgressJSON is `watchman progress --json`; Progress is null on an
// error (keys pinned by TestWatchmanProgress_JSON).
type watchmanProgressJSON struct {
	OK       bool                   `json:"ok"`
	Progress *watchmangoal.Progress `json:"progress"`
	Error    string                 `json:"error"`
}

func runWatchmanProgress(cmd *cobra.Command, _ []string) error {
	p, err := loadWatchmanProgress(cmd)
	w := cmd.OutOrStdout()
	if watchmanProgressFlagJSON {
		out := watchmanProgressJSON{OK: err == nil, Progress: p}
		if err != nil {
			out.Error = err.Error()
		}
		return errors.Join(err, writeJSON(w, out))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(w, "Criteria %d/%d · tasks merged %d/%d · %d running · review rounds today %d · decisions %d, corrected %d\n",
		p.Met, p.Total, p.Merged, p.Tasks, p.Running, p.RoundsToday, p.Decisions, p.Corrections)
	for _, it := range p.Items {
		mark := ""
		if it.Blocked {
			mark = ", blocked"
		}
		if it.SnoozedUntil != nil {
			mark = ", snoozed until " + it.SnoozedUntil.Format(time.DateOnly)
		}
		fmt.Fprintf(w, "  #%d [%s%s] %s\n", it.TargetID, it.Stage, mark, it.Title)
	}
	for _, ev := range p.Timeline {
		fmt.Fprintf(w, "%s  %s\n", ev.At.Local().Format("15:04"), ev.Text)
	}
	return nil
}

func loadWatchmanProgress(cmd *cobra.Command) (*watchmangoal.Progress, error) {
	if watchmanProgressFlagWorkbench == 0 || watchmanProgressFlagSession == 0 {
		return nil, errors.New("--workbench W and --session S are required")
	}
	cfg, err := workspaceConfigFromFlags()
	if err != nil {
		return nil, err
	}
	// It only reads: it never creates or migrates the database.
	database, err := db.OpenExisting(cfg.DBPath(), watchmanCheckBusy)
	if err != nil {
		return nil, fmt.Errorf("opening database: %w", err)
	}
	defer database.Close()
	p, err := watchmangoal.LoadProgress(cmd.Context(), database, watchmanProgressFlagWorkbench, watchmanProgressFlagSession,
		watchmanProgressClock())
	if err != nil {
		return nil, err
	}
	return &p, nil
}
