package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"watchtower/internal/agentbrowser"
	"watchtower/internal/db"
	"watchtower/internal/devpack"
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
// workbench, trusted only when cwd (the server's working directory) lies
// inside one of that workbench's live folders, or at the same place
// (devpack.BrowserPlace: a linked worktree's main checkout). The session id
// is an environment variable: a workspace switched after registration, two
// workspaces at one checkout, or a nested claude started in another
// workbench's checkout would otherwise act for the wrong session. Unset,
// garbage, a gone row, a session with no workbench, a gone workbench or a
// cwd elsewhere is 0, 0 with no error. A failed read is the error.
func browserSession(ctx context.Context, d *db.DB, getenv func(string) string, cwd string) (sessionID, workbenchID int64, err error) {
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
	w, err := d.GetWorkbench(s.WorkbenchID.Int64)
	if errors.Is(err, db.ErrWorkbenchNotFound) {
		return 0, 0, nil
	} else if err != nil {
		return 0, 0, err
	}
	// The home folder stands in only for a workbench with no folder rows
	// at all; rows that are all removed leave no folder to run in.
	rows, err := d.WorkbenchFolders(ctx, w.ID, true)
	if err != nil {
		return 0, 0, err
	}
	folders := []string{w.FolderPath}
	if len(rows) > 0 {
		folders = folders[:0]
		for _, r := range rows {
			if !r.RemovedAt.Valid {
				folders = append(folders, r.FolderPath)
			}
		}
	}
	if cwd == "" {
		return 0, 0, nil
	}
	cwdKey, placeKey := folderKey(cwd), folderKey(devpack.BrowserPlace(cwd))
	for _, f := range folders {
		if pathWithin(cwdKey, folderKey(f)) || pathWithin(placeKey, folderKey(devpack.BrowserPlace(f))) {
			return id, w.ID, nil
		}
	}
	return 0, 0, nil
}

// folderKey is a path for a containment check: symlinks resolved, compared
// exactly. A path spelled in another case than the folder row is no match
// (fail closed), even on a case-insensitive volume.
func folderKey(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Clean(p)
}

// mcpBrowserShutdown is the serve context's signal hook: SIGINT/SIGTERM
// end it, so the server is closed (grant ended, browser stopped, sign-in
// ask withdrawn) on a host's stop as on the client leaving. A test seam.
var mcpBrowserShutdown = func(ctx context.Context) (context.Context, context.CancelFunc) {
	return notifyShutdownContext(ctx, silentShutdownLogf)
}

// mcpBrowserIgnoreSIGPIPE is ignoreSIGPIPE, called as the browser server
// starts: a write to a closed stdout then returns EPIPE instead of killing
// the process before Server.Close ends the grant and stops the browser. A
// test seam: an in-process test never changes the signal disposition.
var mcpBrowserIgnoreSIGPIPE = ignoreSIGPIPE

// browserLaunch is the agent browser's child start; nil is
// agentbrowser.Start. A test seam (a fake child, no Node or Chrome).
var browserLaunch func(ctx context.Context, opts agentbrowser.Options) (agentbrowser.Child, error)

// serveMCPBrowser is `watchtower mcp --browser`: the agent browser's tools
// for the terminal session the environment names (and that session's
// workbench), served over in and out (stdio) until the client leaves or
// ctx ends. Without a session, or with its workbench gone, it still serves
// and every tool refuses. Its output dir is a held private temp dir
// (fsutil.BrowserOutDirPrefix), removed on the way out; a killed server's
// is swept at the next process start. The browser server is closed (grant
// ended, browser stopped, sign-in ask withdrawn) before this returns, so
// the caller closes the database only after it.
func serveMCPBrowser(ctx context.Context, database *db.DB, getenv func(string) string, cwd string,
	in io.ReadCloser, out io.WriteCloser, stderr io.Writer) error {
	mcpBrowserIgnoreSIGPIPE()
	ctx, stop := mcpBrowserShutdown(ctx)
	defer stop()
	// No session: the server still starts; every tool refuses without one.
	sessionID, workbenchID, err := browserSession(ctx, database, getenv, cwd)
	switch {
	case err != nil:
		fmt.Fprintf(stderr, "watchtower: reading terminal session %s: %v; the browser will not open\n",
			strings.TrimSpace(getenv(terminalSessionEnv)), err)
	case sessionID == 0:
		fmt.Fprintf(stderr, "watchtower: no live workbench session for this folder in %s; the browser will not open\n", terminalSessionEnv)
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
		Requirements: browserRequirements, Launch: browserLaunch,
	})
	if err != nil {
		return err
	}
	defer srv.Close()

	// The SDK detaches a handler's ctx from Run's (jsonrpc2 notDone) and its
	// Close waits for in-flight handlers, so a call blocked in the browser
	// would keep Run, and srv.Close below, from ever running after a
	// shutdown or the client leaving: each handler's ctx also ends with
	// callsCtx, which ends with the serve ctx and when stdin stops for good
	// (EOF: the client gone; or bad input that ends the SDK's read loop).
	callsCtx, endCalls := context.WithCancel(ctx)
	defer endCalls()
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
			stopAfter := context.AfterFunc(callsCtx, cancel)
			defer stopAfter()
			return srv.Call(hctx, name, args), nil
		})
	}
	return s.Run(ctx, &mcpsdk.IOTransport{Reader: newReadEndReader(in, endCalls), Writer: out})
}

// readEndReader frames stdin for the SDK and calls end when reading
// stops for good. The SDK's read loop (go-sdk v1.6.1
// internal/jsonrpc2/conn.go readIncoming) exits on any error from its
// connection's Read: EOF, a JSON syntax error or trailing bytes from the
// decoder (mcp/transport.go newIOConn), or a value that is no JSON-RPC
// message (readBatch). It closes the connection only once no call is in
// flight (conn.go updateInFlight), so a blocked call would keep it open
// for ever, and no hook shows that exit before then. So this reader
// decodes each value itself and hands the SDK only valid messages, one a
// line. Its own error (EOF, a read error, bad JSON, a value
// jsonrpc.DecodeMessage refuses, or a batch: a JSON array) calls end and
// goes to the SDK, which then stops reading as well. Batches are refused
// here for every protocol version (the SDK refuses them from 2025-06-18;
// MCP clients do not send them).
type readEndReader struct {
	in      io.ReadCloser
	dec     *json.Decoder
	end     context.CancelFunc
	pending []byte
	err     error
}

func newReadEndReader(in io.ReadCloser, end context.CancelFunc) *readEndReader {
	return &readEndReader{in: in, dec: json.NewDecoder(in), end: end}
}

func (r *readEndReader) Read(p []byte) (int, error) {
	if len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		var raw json.RawMessage
		err := r.dec.Decode(&raw)
		if err == nil && len(raw) > 0 && raw[0] == '[' {
			err = errors.New("JSON-RPC batches are not accepted")
		}
		if err == nil {
			_, err = jsonrpc.DecodeMessage(raw)
		}
		if err != nil {
			r.err = err
			r.end()
			return 0, err
		}
		r.pending = append(raw, '\n')
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

func (r *readEndReader) Close() error { return r.in.Close() }

// stdoutCloser is stdout for the transport: closing the connection leaves
// the process's stdout open, as the SDK's StdioTransport does.
type stdoutCloser struct{ io.Writer }

func (stdoutCloser) Close() error { return nil }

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
