package cmd

import "github.com/spf13/cobra"

// aohCmd is the always-on hub command group (always-on hub spec; Phase 1
// plan). Its verbs read files of the data root, not the database, unless a
// verb sets its own pre-run.
var aohCmd = &cobra.Command{
	Use:               "aoh",
	Short:             "Set up this host as the workspace's always-on hub",
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
}

func init() {
	rootCmd.AddCommand(aohCmd)
}
