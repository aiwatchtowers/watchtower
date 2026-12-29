package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"watchtower/internal/agentkind"
	"watchtower/internal/config"
	"watchtower/internal/db"
	"watchtower/internal/harness"
)

// Codex starts the next model step after a blocked Stop without a new prompt.
// Run both checks in parallel, as separate Codex handlers did, and emit their
// combined decision before a single writer is allowed to mark the session idle.
func codexCombinedStopBlocked(parent context.Context, h harness.Harness, stdout, stderr io.Writer, cfg *config.Config, database *db.DB,
	row db.TerminalSession, in hookEvent, at time.Time) bool {
	ctx, cancel := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer cancel()

	var askLog bytes.Buffer
	ask := make(chan string, 1)
	go func() {
		reason := ""
		defer func() {
			if r := recover(); r != nil {
				fmt.Fprintf(&askLog, "watchtower: ask guard skipped: %v\n", r)
			}
			ask <- reason
		}()
		reason = askGuardStopReason(ctx, &askLog, cfg, in, at.Truncate(time.Millisecond), askGuardTarget{
			workbenchID: row.WorkbenchID.Int64, rowID: row.ID, inSession: in.SessionID != "", kind: agentkind.Kind(row.Kind),
		})
	}()
	var reasons []string
	if !in.StopHookActive {
		if reason := codexDriftStopReason(ctx, stderr, cfg, database, row.WorkbenchID.Int64); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	if reason := <-ask; reason != "" {
		reasons = append(reasons, reason)
	}
	_, _ = askLog.WriteTo(stderr)
	if ctx.Err() != nil {
		return true // the hook was interrupted before the turn end was confirmed
	}
	return writeStopBlock(stdout, h, strings.Join(reasons, "\n\n"))
}

// A failed drift check lets the stop pass unless the independent ask guard blocked it.
func codexDriftStopReason(ctx context.Context, stderr io.Writer, cfg *config.Config, database *db.DB, id int64) (reason string) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(stderr, "watchtower: board drift check failed: %v\n", r)
		}
	}()
	return stopHookDriftReason(ctx, stderr, database, id, driftCacheDir(cfg))
}
