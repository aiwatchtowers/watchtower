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
	"strconv"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/fsutil"
)

// mcpFlagBrowser is `--browser`: the agent browser's MCP server
// (serveMCPBrowser), registered by `watchtower browser enable`. It names no
// workbench: the terminal session it runs in does.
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
	return checkMCPBrowserFlags(changed)
}

// checkMCPBrowserFlags refuses --browser next to any mcp flag but
// --db-path: the browser mode mounts no Watchtower tool, and the workbench
// comes from the terminal session, never from --workbench.
func checkMCPBrowserFlags(changed []string) error {
	var others []string
	for _, name := range changed {
		if name != "browser" && name != "db-path" {
			others = append(others, "--"+name)
		}
	}
	if len(others) > 0 {
		slices.Sort(others)
		return fmt.Errorf("--browser takes its workbench from the terminal session and no other mcp flag: drop %s", strings.Join(others, ", "))
	}
	return nil
}

// browserSession is the terminal session the environment names and its
// workbench; unset, garbage, a gone row, a session with no workbench or
// whose workbench is gone is 0, 0 with no error. A failed read is the error.
func browserSession(d *db.DB, getenv func(string) string) (sessionID, workbenchID int64, err error) {
	id, perr := strconv.ParseInt(strings.TrimSpace(getenv(terminalSessionEnv)), 10, 64)
	if perr != nil || id <= 0 {
		return 0, 0, nil //nolint:nilerr // garbage in the environment names no session
	}
	s, err := d.GetTerminalSession(id)
	if errors.Is(err, db.ErrTerminalSessionNotFound) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, err
	}
	if !s.WorkbenchID.Valid || s.WorkbenchID.Int64 <= 0 {
		return 0, 0, nil
	}
	if _, err := d.GetWorkbench(s.WorkbenchID.Int64); errors.Is(err, db.ErrWorkbenchNotFound) {
		return 0, 0, nil
	} else if err != nil {
		return 0, 0, err
	}
	return id, s.WorkbenchID.Int64, nil
}

// mcpBrowserShutdown is the serve context's signal hook: SIGINT/SIGTERM
// end it, so the server is closed (grant ended, browser stopped, sign-in
// ask withdrawn) on a host's stop as on the client leaving. A test seam.
var mcpBrowserShutdown = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return notifyShutdownContext(ctx, silentShutdownLogf)
}

// serveMCPBrowser is `watchtower mcp --browser`: the agent browser's tools
// for the terminal session the environment names (and that session's
// workbench), served over t until the client leaves or ctx ends. Without a
// session, or with its workbench gone, it still serves and every tool
// refuses. Its output dir is a held
// private temp dir (fsutil.BrowserOutDirPrefix), removed on the way out; a
// killed server's is swept at the next process start. The browser server
// is closed (grant ended, browser stopped, sign-in ask withdrawn) before
// this returns, so the caller closes the database only after it.
func serveMCPBrowser(ctx context.Context, database *db.DB, getenv func(string) string, t mcpsdk.Transport, stderr io.Writer) error {
	ctx, stop := mcpBrowserShutdown(ctx)
	defer stop()
	// No session: the server still starts; browser_open refuses without one.
	sessionID, workbenchID, err := browserSession(database, getenv)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "watchtower: reading terminal session %s: %v; the browser will not open\n",
			strings.TrimSpace(getenv(terminalSessionEnv)), err)
	case sessionID == 0:
		fmt.Fprintf(stderr, "watchtower: no live workbench session in %s; the browser will not open\n", terminalSessionEnv)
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

	// The SDK detaches a handler's ctx from Run's (jsonrpc2 notDone) and its
	// Close waits for in-flight handlers, so a call blocked in the browser
	// would keep Run, and srv.Close below, from ever running after a
	// shutdown: each handler's ctx also ends with the serve ctx.
	serveCtx := ctx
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
			hctx, cancel := context.WithCancel(ctx)
			defer cancel()
			stopAfter := context.AfterFunc(serveCtx, cancel)
			defer stopAfter()
			return srv.Call(hctx, name, args), nil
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
