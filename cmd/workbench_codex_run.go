package cmd

import (
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"watchtower/internal/codexrun"
	"watchtower/internal/sessionhost"
)

// codexSocketDir is a seam: no test touches this Mac's real socket folder.
var codexSocketDir = sessionhost.OwnSocketDir

var workbenchCodexRunCmd = &cobra.Command{
	Use:   "codex-run -- <codex> [args...]",
	Short: "Run Codex in this terminal behind its app-server",
	Long: "Starts a Codex app-server on a private socket and the normal Codex screen connected to it, so the\n" +
		"session host can hand the session a message without its prompt. Everything after the first `--` is\n" +
		"the Codex launch line. When the app-server does not start, that line runs as it is. The exit code\n" +
		"is Codex's; 1 when the app-server ends under a running screen.",
	// A terminal's launcher: reads no config and opens no database.
	PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
	RunE: func(cmd *cobra.Command, args []string) error {
		if cmd.ArgsLenAtDash() != 0 || len(args) == 0 {
			return usageError("usage: watchtower workbench %s", cmd.Use)
		}
		dir, err := codexSocketDir()
		if err != nil {
			fmt.Fprintln(os.Stderr, err) // codexrun runs plain Codex then
		}
		if code := codexrun.Run(cmd.Context(), args, codexrun.Options{SocketDir: dir}); code != 0 {
			return &exitCodeError{code: code, err: errQuietExit}
		}
		return nil
	},
}

func init() { workbenchCmd.AddCommand(workbenchCodexRunCmd) }
