package acpkit

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"watchtower/internal/fsutil"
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
