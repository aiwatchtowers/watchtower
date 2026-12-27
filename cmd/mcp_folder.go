package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"watchtower/internal/foldertools"
	internalmcp "watchtower/internal/mcp"
)

var (
	// mcpFlagReadFolder is `--read-folder <abs>`: the folder tools for that
	// folder beside the plain read tools.
	mcpFlagReadFolder string
	// mcpFlagFolderOnly is `--folder-only`: the folder tools alone, with no
	// config and no database.
	mcpFlagFolderOnly bool
)

func init() {
	mcpCmd.Flags().StringVar(&mcpFlagReadFolder, "read-folder", "", "folder mode: add tools that list, search and read the files of this folder (an absolute path)")
	mcpCmd.Flags().BoolVar(&mcpFlagFolderOnly, "folder-only", false, "with --read-folder: only the folder tools, without Watchtower's config and data")
}

// mcpFolderMode reports whether the command line names the folder mode. On
// Changed, not the values: `--read-folder ""` is a bad folder, never a server
// without one.
func mcpFolderMode(cmd *cobra.Command) bool {
	return cmd.Flags().Changed("read-folder") || cmd.Flags().Changed("folder-only")
}

// checkMCPFolderFlags refuses every mcp flag the folder mode does not name:
// no chat, workbench or other write surface reads a folder, a future one
// included.
func checkMCPFolderFlags(cmd *cobra.Command) error {
	if !cmd.Flags().Changed("read-folder") {
		return errors.New("--folder-only needs --read-folder")
	}
	var others []string
	cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		switch f.Name {
		case "read-folder", "folder-only", "ready-file":
			return
		case "db-path":
			if !mcpFlagFolderOnly {
				return
			}
		}
		if f.Changed {
			others = append(others, "--"+f.Name)
		}
	})
	if len(others) == 0 {
		return nil
	}
	mode := "--read-folder"
	if mcpFlagFolderOnly {
		mode += " --folder-only"
	}
	return fmt.Errorf("%s does not go with other modes: drop %s", mode, strings.Join(others, ", "))
}

// openMCPFolder opens --read-folder's folder.
func openMCPFolder() (*foldertools.Folder, error) {
	folder, err := foldertools.Open(mcpFlagReadFolder)
	if err != nil {
		return nil, fmt.Errorf("--read-folder: %w", err)
	}
	return folder, nil
}

// serveMCP serves srv over stdio until the client leaves or the process is
// told to stop.
func serveMCP(cmd *cobra.Command, srv *internalmcp.Server) error {
	// Told to stop (chat.stopProc's SIGTERM, Claude Code's SIGINT and then
	// SIGTERM), the server ends the calls that wait for the owner, which
	// withdraw their card, and the folder calls, which stop their git, and
	// gives the others a few seconds. A second signal changes nothing, so it
	// cannot cut that off; only SIGKILL does.
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := srv.ServeStdio(ctx)
	if ctx.Err() != nil && cmd.Context().Err() == nil {
		return nil // stopped as asked
	}
	return err
}
