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
// agent may not flip it.
var workbenchWakesCmd = &cobra.Command{
	Use:   "wakes",
	Short: "Turn agent wakes on or off for a workbench",
	Long: "on lets a message from one agent session wake a stopped session of the same workbench (within\n" +
		"the wake limits); off makes such a message wait for the receiver's next run. A workbench with no\n" +
		"setting has wakes on. Refused under an AI agent: the owner decides.",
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
