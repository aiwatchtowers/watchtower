package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// mcpFlagBrowser is `--browser`: the agent browser's MCP server for one
// workbench (serveMCPBrowser), registered by `watchtower browser enable`.
var mcpFlagBrowser bool

// checkMCPBrowserCmd is checkMCPBrowserFlags over the mcp flags the run
// set (the root's persistent --workspace and --config are not mcp flags and
// stay allowed: the registration passes them).
func checkMCPBrowserCmd(cmd *cobra.Command) error {
	var changed []string
	cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		if f.Changed {
			changed = append(changed, f.Name)
		}
	})
	return checkMCPBrowserFlags(changed, mcpFlagWorkbench)
}

// checkMCPBrowserFlags refuses --browser without a workbench and next to
// any mcp flag but --workbench and --db-path: the browser mode mounts no
// Watchtower tool.
func checkMCPBrowserFlags(changed []string, workbenchID int64) error {
	if workbenchID <= 0 {
		return errors.New("--browser needs --workbench N (a workbench id)")
	}
	var others []string
	for _, name := range changed {
		if name != "browser" && name != workbenchFlag && name != "db-path" {
			others = append(others, "--"+name)
		}
	}
	if len(others) > 0 {
		slices.Sort(others)
		return fmt.Errorf("--browser runs with --workbench only: drop %s", strings.Join(others, ", "))
	}
	return nil
}

// mcpBrowserShutdown is the serve context's signal hook: SIGINT/SIGTERM
// end it, so the server is closed (grant ended, browser stopped, sign-in
// ask withdrawn) on a host's stop as on the client leaving. A test seam.
var mcpBrowserShutdown = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return notifyShutdownContext(ctx, silentShutdownLogf)
}

// serveMCPBrowser is `watchtower mcp --browser --workbench N`: the agent
// browser's tools for the terminal session the environment names, served
// over t until the client leaves or ctx ends. Its output dir is a held
// private temp dir (fsutil.BrowserOutDirPrefix), removed on the way out; a
// killed server's is swept at the next process start. The browser server
// is closed (grant ended, browser stopped, sign-in ask withdrawn) before
// this returns, so the caller closes the database only after it.
func serveMCPBrowser(ctx context.Context, database *db.DB, workbenchID int64, getenv func(string) string, t mcpsdk.Transport, stderr io.Writer) error {
	ctx, stop := mcpBrowserShutdown(ctx)
	defer stop()
	if _, err := database.GetWorkbench(workbenchID); err != nil {
		return fmt.Errorf("workbench %d: %w", workbenchID, err)
	}
	// No session: the server still starts; browser_open refuses without one.
	sessionID, err := terminalSessionID(database, workbenchID, getenv)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "watchtower: reading terminal session %s: %v; the browser will not open\n",
			strings.TrimSpace(getenv(terminalSessionEnv)), err)
	case sessionID == 0:
		fmt.Fprintf(stderr, "watchtower: no terminal session of workbench %d in %s; the browser will not open\n",
			workbenchID, terminalSessionEnv)
	}
	dir, err := os.MkdirTemp("", fsutil.BrowserOutDirPrefix+"*")
	if err != nil {
		return fmt.Errorf("creating the browser output dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	release, err := fsutil.HoldTempHome(dir)
	if err != nil {
		// Unheld, the dir may be swept under a server older than the sweep
		// age: its result files then fail to read, nothing else.
		fmt.Fprintf(stderr, "watchtower: %v\n", err)
	}
	defer release()

	srv, err := agentbrowser.NewServer(agentbrowser.Config{
		DB: database, WorkbenchID: workbenchID, SessionID: sessionID, OutputDir: dir,
		Logger:       log.New(stderr, "", log.LstdFlags),
		Requirements: browserRequirements,
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "watchtower-browser", Title: "Watchtower agent browser", Version: Version}, nil)
	for _, tool := range agentbrowser.ServerTools() {
		name := tool.Name
		s.AddTool(tool, func(ctx context.Context, req *mcpsdk.CallToolRequest) (*mcpsdk.CallToolResult, error) {
			args, ok := browserToolArgs(req.Params.Arguments)
			if !ok {
				// The tool never runs, so there is no call to audit.
				return &mcpsdk.CallToolResult{IsError: true,
					Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "the arguments must be a JSON object"}}}, nil
			}
			return srv.Call(ctx, name, args), nil
		})
	}
	return s.Run(ctx, t)
}

// browserToolArgs reads a tool call's arguments as a JSON object; absent
// or null arguments are an empty one. ok is false for anything else.
func browserToolArgs(raw json.RawMessage) (args map[string]any, ok bool) {
	args = map[string]any{}
	if len(raw) == 0 || string(raw) == "null" {
		return args, true
	}
	if json.Unmarshal(raw, &args) != nil {
		return nil, false
	}
	return args, true
}
