package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
)

var browserCmd = &cobra.Command{
	Use:   "browser",
	Short: "Turn the agent browser on or off for a workbench, and read its log",
	Long: `The agent browser gives a workbench's coding agent a headless Chrome on the
domains the owner grants, through a second MCP server (watchtower-browser,
'watchtower mcp --browser --workbench N').

  enable   register the server in every folder of the workbench
  disable  remove that registration (and only it)
  status   show the registration per folder and what the browser needs
  log      show a terminal session's browser calls: time, tool, host, bytes, ok`,
}

var (
	flagBrowserWorkbench int64
	flagBrowserSession   int64
)

// browserRequirements is agentbrowser.CheckRequirements; a test seam, so no
// test looks for the real Node or Chrome.
var browserRequirements = agentbrowser.CheckRequirements

func init() {
	rootCmd.AddCommand(browserCmd)
	for _, c := range []*cobra.Command{
		{Use: "enable", Short: "Register the browser MCP server in the workbench's folders", Args: cobra.NoArgs, RunE: runBrowserEnable},
		{Use: "disable", Short: "Remove the browser MCP server from the workbench's folders", Args: cobra.NoArgs, RunE: runBrowserDisable},
		{Use: "status", Short: "Show the browser's registration and requirements", Args: cobra.NoArgs, RunE: runBrowserStatus},
	} {
		c.Flags().Int64Var(&flagBrowserWorkbench, workbenchFlag, 0, "workbench id")
		browserCmd.AddCommand(c)
	}
	logCmd := &cobra.Command{Use: "log", Short: "Show a terminal session's browser calls", Args: cobra.NoArgs, RunE: runBrowserLog}
	logCmd.Flags().Int64Var(&flagBrowserSession, "session", 0, "terminal session id")
	browserCmd.AddCommand(logCmd)
}

// browserFolders is the install options for every folder of the workbench
// whose registration is its own: the live folder rows (the home folder when
// there are none), one per registration place — a folder in a linked
// worktree registers in its main checkout, shared with the others there.
func browserFolders(ctx context.Context, database *db.DB, workbenchID int64) ([]devpack.WorkbenchInstallOptions, error) {
	if workbenchID <= 0 {
		return nil, errors.New("--workbench N is required (a workbench id)")
	}
	w, err := database.GetWorkbench(workbenchID)
	if err != nil {
		return nil, fmt.Errorf("workbench %d: %w", workbenchID, err)
	}
	base, err := workbenchInstallOptions(w)
	if err != nil {
		return nil, err
	}
	rows, err := database.WorkbenchFolders(ctx, workbenchID, false)
	if err != nil {
		return nil, err
	}
	paths := []string{w.FolderPath}
	if len(rows) > 0 {
		paths = paths[:0]
		for _, r := range rows {
			paths = append(paths, r.FolderPath)
		}
	}
	var out []devpack.WorkbenchInstallOptions
	var seen []string
	for _, p := range paths {
		place := p
		if main, linked := devpack.MainCheckout(p); linked {
			place = main
		}
		if containsFold(seen, place) {
			continue
		}
		seen = append(seen, place)
		o := base
		o.Folder = p
		out = append(out, o)
	}
	return out, nil
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// openBrowserFolders opens the database and lists the workbench's folders.
func openBrowserFolders(cmd *cobra.Command) (*db.DB, []devpack.WorkbenchInstallOptions, error) {
	database, err := openDBFromConfig()
	if err != nil {
		return nil, nil, err
	}
	folders, err := browserFolders(cmd.Context(), database, flagBrowserWorkbench)
	if err != nil {
		_ = database.Close()
		return nil, nil, err
	}
	return database, folders, nil
}

// runBrowserEnable registers the server in each folder. Every folder is
// tried; the failures come back joined, so a non-zero exit names each one.
// The opt-in is the owner's: refused under an AI agent (AGENT-07's markers),
// so a session cannot give itself the browser. Disable stays open.
func runBrowserEnable(cmd *cobra.Command, _ []string) error {
	if err := refuseUnderAgent("enable the agent browser"); err != nil {
		return err
	}
	database, folders, err := openBrowserFolders(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()
	var errs []error
	for _, o := range folders {
		place, err := devpack.RegisterBrowserMCP(cmd.Context(), o)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
			continue
		}
		fmt.Fprintf(out, "registered %s in %s\n", devpack.BrowserMCPServerName, place)
	}
	if len(errs) == 0 {
		fmt.Fprintln(out, "New agent sessions in these folders get the browser tools; running ones need a restart.")
		printBrowserRequirements(cmd.Context(), out)
	}
	return errors.Join(errs...)
}

// runBrowserDisable removes the server's registration from each folder;
// a folder without one is reported, not an error.
func runBrowserDisable(cmd *cobra.Command, _ []string) error {
	database, folders, err := openBrowserFolders(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()
	var errs []error
	for _, o := range folders {
		removed, err := devpack.UnregisterBrowserMCP(cmd.Context(), o)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
		case removed:
			fmt.Fprintf(out, "removed %s from %s\n", devpack.BrowserMCPServerName, o.Folder)
		default:
			fmt.Fprintf(out, "%s: not registered\n", o.Folder)
		}
	}
	return errors.Join(errs...)
}

// runBrowserStatus prints each folder's registration and the requirements.
// It reports; a missing requirement is a line, not an exit code.
func runBrowserStatus(cmd *cobra.Command, _ []string) error {
	database, folders, err := openBrowserFolders(cmd)
	if err != nil {
		return err
	}
	defer database.Close()
	out := cmd.OutOrStdout()
	var errs []error
	for _, o := range folders {
		on, err := devpack.BrowserMCPRegistered(cmd.Context(), o)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", o.Folder, err))
		case on:
			fmt.Fprintf(out, "%s: registered\n", o.Folder)
		default:
			fmt.Fprintf(out, "%s: not registered\n", o.Folder)
		}
	}
	printBrowserRequirements(cmd.Context(), out)
	return errors.Join(errs...)
}

func printBrowserRequirements(ctx context.Context, out io.Writer) {
	err := browserRequirements(ctx)
	if err == nil {
		fmt.Fprintln(out, "requirements: Node.js 20+, npx and Google Chrome found")
		return
	}
	fmt.Fprintln(out, "requirements missing:")
	for _, line := range strings.Split(err.Error(), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			fmt.Fprintf(out, "  - %s\n", line)
		}
	}
}

// runBrowserLog prints the session's audit rows, oldest first: time, tool,
// host, bytes out, ok — the whole row the audit keeps but its ids.
func runBrowserLog(cmd *cobra.Command, _ []string) error {
	if flagBrowserSession <= 0 {
		return errors.New("--session N is required (a terminal session id)")
	}
	database, err := openDBFromConfig()
	if err != nil {
		return err
	}
	defer database.Close()
	rows, err := database.BrowserAudit(cmd.Context(), flagBrowserSession)
	if err != nil {
		return err
	}
	out := cmd.OutOrStdout()
	if len(rows) == 0 {
		fmt.Fprintf(out, "no browser calls recorded for session %d\n", flagBrowserSession)
		return nil
	}
	for _, r := range rows {
		status := "ok"
		if !r.OK {
			status = "failed"
		}
		host := r.Host
		if host == "" {
			host = "-"
		}
		fmt.Fprintf(out, "%s  %-18s  %-30s  %8d  %s\n", r.CreatedAt.Local().Format("2006-01-02 15:04:05"), r.Tool, host, r.BytesOut, status)
	}
	return nil
}
