package cmd

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"watchtower/internal/fsutil"
	"watchtower/internal/tools"
)

// A chat session's liveness lease (#2595): every gated chat run — a warm
// `ai session` and a one-shot `ai query --tools chat` — holds an exclusive
// flock on <workspace>/chat-leases/<token>.lock for as long as it runs. The
// kernel drops the lock when the process dies (a crash, a kill, the Mac
// shutting down), so a sweep that can take the lock knows the run is gone;
// one that cannot leaves the run's rows alone. Rows with no lease file (an
// older build, a token whose file was removed) fall back to the age rules
// (tools.SessionUnknown).
//
// Writers: only the holder creates and locks its own file; a sweep takes
// the lock of a dead token and removes the file while holding it. A run
// cannot be live without its lock, so the sweep never wins against a
// running holder.

// chatLeaseDir is the lease folder beside the database.
func chatLeaseDir(dbPath string) string {
	return filepath.Join(filepath.Dir(dbPath), "chat-leases")
}

func chatLeasePath(dir, token string) (string, bool) {
	if dir == "" || token == "" || strings.ContainsAny(token, `/\`) || token == "." || token == ".." {
		return "", false
	}
	return filepath.Join(dir, token+".lock"), true
}

// holdChatLease takes token's lease for the run; release frees it (the
// process's exit does too).
func holdChatLease(dir, token string) (release func(), err error) {
	path, ok := chatLeasePath(dir, token)
	if !ok {
		return nil, errors.New("no lease folder or token")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("creating the chat lease folder: %w", err)
	}
	unlock, ok, err := fsutil.TryLockFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("chat lease %s is held by another process", token)
	}
	return unlock, nil
}

// chatLeaseLiveness asks the leases under dir.
func chatLeaseLiveness(dir string) tools.SessionLiveness {
	return func(token string) tools.SessionState {
		path, ok := chatLeasePath(dir, token)
		if !ok {
			return tools.SessionUnknown
		}
		if _, err := os.Stat(path); err != nil {
			return tools.SessionUnknown
		}
		unlock, free, err := fsutil.TryLockFile(path)
		switch {
		case err != nil:
			return tools.SessionLive // cannot tell: never expire a run that may be alive
		case !free:
			return tools.SessionLive
		}
		_ = os.Remove(path) // the holder is gone; no one takes this token again
		unlock()
		return tools.SessionDead
	}
}
