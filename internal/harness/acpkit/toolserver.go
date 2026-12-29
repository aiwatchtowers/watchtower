package acpkit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"watchtower/internal/fsutil"
	"watchtower/internal/logredact"
)

// Why the tools of a call's `watchtower mcp` server were not there to its end.
var (
	ErrToolsNotStarted = errors.New("tools_not_started") // no ready file
	ErrToolsStopped    = errors.New("tools_stopped")     // no server holds its lock
)

// ToolServerAlive says whether the server that made readyFile still lives: nil,
// one of the two errors above, or why it cannot be known. The server makes the
// file once its client is there, and then holds a shared lock on it until it
// ends, in any way. An agent may start two on one file; one that lives is
// enough. The file is there a moment before its lock, so ask at the end of a
// turn, before the agent is closed, and not while the server starts.
func ToolServerAlive(readyFile string) error {
	if _, err := os.Stat(readyFile); errors.Is(err, fs.ErrNotExist) {
		return ErrToolsNotStarted
	} else if err != nil {
		return fmt.Errorf("looking for the tool server's file: %w", err)
	}
	held, err := fsutil.ProbeLockFile(readyFile)
	if err != nil {
		return fmt.Errorf("checking the tool server: %w", err)
	}
	if !held {
		return ErrToolsStopped
	}
	return nil
}

// ToolServerArgs is the command line of a call's `watchtower mcp` server; nil =
// the call has none. dbPath is "" when the call may not have the database. The
// server of a call with a folder takes no flag of more but its config scope,
// which goes with the database.
func ToolServerArgs(readFolder, dbPath string, more []string) []string {
	switch {
	case readFolder == "" && dbPath == "":
		return nil
	case readFolder == "":
		return append([]string{"mcp", "--db-path", dbPath}, more...)
	case dbPath == "":
		return []string{"mcp", "--read-folder", readFolder, "--folder-only"}
	}
	return append([]string{"mcp", "--read-folder", readFolder, "--db-path", dbPath}, ConfigScope(more)...)
}

// ToolsLost is what the owner reads when an answer does not count since the
// call's tools were not there to its end: it may rest on a part of what it was
// to read. err is ToolServerAlive's, nil for nil; one that is neither of its two
// is a check that could not be made, and then nobody knows. product is the name
// of the CLI.
func ToolsLost(err error, product string) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrToolsNotStarted):
		return logredact.Errorf("Watchtower's tools did not start in %s (%w). Try again", product, ErrToolsNotStarted)
	case errors.Is(err, ErrToolsStopped):
		return logredact.Errorf("Watchtower's tools stopped during the answer (%w). Try again", ErrToolsStopped)
	}
	var at *fs.PathError
	if errors.As(err, &at) {
		err = at.Err // without the path
	}
	return logredact.Errorf("Watchtower could not check that its tools were there to the end of the answer. Try again. The check said: %s", logredact.Text(err.Error()))
}

// ConfigScope keeps the flags of args that say which config file and workspace
// a watchtower process reads (--config, --workspace) and drops the rest. A
// server that takes no other flag of the caller still gets these: it judges the
// sources kept on this Mac by that file (LOCAL-01).
func ConfigScope(args []string) []string {
	var scope []string
	for i := 0; i < len(args); i++ {
		name, _, joined := strings.Cut(args[i], "=")
		if name != "--config" && name != "--workspace" {
			continue
		}
		scope = append(scope, args[i])
		if !joined && i+1 < len(args) {
			i++
			scope = append(scope, args[i])
		}
	}
	return scope
}
