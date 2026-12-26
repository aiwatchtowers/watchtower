package cmd

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbus"
)

// `workbench wakes on|off` is the owner's switch for agent wakes (spec
// 2026-12-13 §4.4): off, a message to a stopped session waits for its next
// run. The owner runs it from a terminal (v1 has no Desktop toggle); an
// agent may not flip it. `workbench wakes list` shows the last 7 days of
// wakes with their cause and outcome (§4.5).
var workbenchWakesCmd = &cobra.Command{
	Use:   "wakes",
	Short: "Turn agent wakes on or off for a workbench, or list its wakes",
	Long: "on lets a message from one agent session wake a stopped session of the same workbench (within\n" +
		"the wake limits); off makes such a message wait for the receiver's next run. A workbench with no\n" +
		"setting has wakes on. on and off are refused under an AI agent: the owner decides. list shows the\n" +
		"last 7 days of wakes, newest first, with the message each was for and how it ended.",
}

var (
	wakesFlagWorkbench int64
	wakesFlagJSON      bool
)

// wakesOutput is on's and off's answer.
type wakesOutput struct {
	WorkbenchID int64 `json:"workbench_id"`
	AgentWakes  bool  `json:"agent_wakes"`
}

// wakeRow is one wake in list's --json answer: outcome is its state
// (waking, resumed, failed) with reason; cause is the queued row it was
// for, null when no such row is left.
type wakeRow struct {
	ID           int64      `json:"id"`
	SessionID    int64      `json:"session_id"`
	SessionTitle string     `json:"session_title"`
	At           string     `json:"at"`
	Outcome      string     `json:"outcome"`
	Reason       string     `json:"reason,omitempty"`
	FinishedAt   string     `json:"finished_at,omitempty"`
	Cause        *wakeCause `json:"cause"`
}

// wakeCause is the queued row a wake was for; from_session_id 0 is a
// deleted sender.
type wakeCause struct {
	MessageID     int64  `json:"message_id"`
	FromSessionID int64  `json:"from_session_id"`
	Kind          string `json:"kind"`
}

func init() {
	for _, on := range []bool{true, false} {
		use := "off"
		if on {
			use = "on"
		}
		c := &cobra.Command{Use: use, Short: "Turn agent wakes " + use, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return runWorkbenchWakes(cmd, on) }}
		c.Flags().Int64Var(&wakesFlagWorkbench, workbenchFlag, 0, "workbench id")
		c.Flags().BoolVar(&wakesFlagJSON, "json", false, "output JSON")
		workbenchWakesCmd.AddCommand(c)
	}
	list := &cobra.Command{Use: "list", Short: "List the workbench's wakes of the last 7 days", Args: cobra.NoArgs,
		RunE: runWorkbenchWakesList}
	list.Flags().Int64Var(&wakesFlagWorkbench, workbenchFlag, 0, "workbench id")
	list.Flags().BoolVar(&wakesFlagJSON, "json", false, "output JSON")
	workbenchWakesCmd.AddCommand(list)
	workbenchCmd.AddCommand(workbenchWakesCmd)
}

func runWorkbenchWakes(cmd *cobra.Command, on bool) error {
	if err := refuseUnderAgent("switch agent wakes"); err != nil {
		return err
	}
	if wakesFlagWorkbench <= 0 {
		return usageError("--workbench: a positive workbench id is required")
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := agentbus.SetWakes(cmdContext(cmd), database, wakesFlagWorkbench, on, time.Now()); err != nil {
		return err //nolint:wrapcheck // SetWakes names the workbench
	}
	out := wakesOutput{WorkbenchID: wakesFlagWorkbench, AgentWakes: on}
	if wakesFlagJSON {
		return writeJSON(cmd.OutOrStdout(), out)
	}
	state := "off"
	if on {
		state = "on"
	}
	fmt.Fprintf(cmd.OutOrStdout(), "workbench %d: agent wakes %s\n", out.WorkbenchID, state)
	return nil
}

func runWorkbenchWakesList(cmd *cobra.Command, _ []string) error {
	if wakesFlagWorkbench <= 0 {
		return usageError("--workbench: a positive workbench id is required")
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if err := workbenchListScope(database, wakesFlagWorkbench, "wakes"); err != nil {
		return err
	}
	wakes, err := agentbus.ListWakes(cmdContext(cmd), database, wakesFlagWorkbench, time.Now())
	if err != nil {
		return err //nolint:wrapcheck // ListWakes names the workbench
	}
	rows := make([]wakeRow, 0, len(wakes))
	for _, w := range wakes {
		r := wakeRow{ID: w.ID, SessionID: w.SessionID, SessionTitle: w.SessionTitle, At: w.At,
			Outcome: w.State, Reason: w.Reason, FinishedAt: w.FinishedAt}
		if w.Cause != nil {
			r.Cause = &wakeCause{MessageID: w.Cause.MessageID, FromSessionID: w.Cause.FromSessionID, Kind: w.Cause.Kind}
		}
		rows = append(rows, r)
	}
	if wakesFlagJSON {
		return writeJSON(cmd.OutOrStdout(), rows)
	}
	for _, r := range rows {
		cause := "cause unknown"
		if r.Cause != nil {
			// Owner lines never wake (delivery's ownerChat), so a cause without a sender lost its sender row.
			from := "a deleted session"
			if r.Cause.FromSessionID != 0 {
				from = fmt.Sprintf("#%d", r.Cause.FromSessionID)
			}
			cause = fmt.Sprintf("%s %d from %s", r.Cause.Kind, r.Cause.MessageID, from)
		}
		outcome := r.Outcome
		if r.Reason != "" {
			outcome += ": " + plainText(r.Reason)
		}
		fmt.Fprintf(cmd.OutOrStdout(), "%s\t#%d %s\t%s\t%s\n", r.At, r.SessionID, plainText(r.SessionTitle), cause, outcome)
	}
	return nil
}
