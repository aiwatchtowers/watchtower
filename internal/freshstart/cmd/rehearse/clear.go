package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"watchtower/internal/config"
	"watchtower/internal/daemon"
	"watchtower/internal/db"
	"watchtower/internal/db/lockmetrics"
)

// lockThresholdEnv is lockmetrics' variable: 0 records every write
// transaction. It is read once per process, at the first one.
const lockThresholdEnv = "WATCHTOWER_DBLOCK_THRESHOLD_MS"

// clearedLine is what the daemon logs when it cleared the Inbox.
const clearedLine = "fresh start: the old Inbox was cleared"

// clear does what the start of the daemon does (runSyncDaemon in
// cmd/sync.go), by the same functions and in the same order, for a daemon that
// was never linked. Never Daemon.Run: no sync, no hub, no agents.
func (r *rehearsal) clear(ctx context.Context) error {
	cfg, err := r.config()
	if err != nil {
		return err
	}
	if err := os.Setenv(lockThresholdEnv, "0"); err != nil {
		return at("setting the threshold of the lock metrics", err)
	}
	return r.writeMigrated(ctx, func(d *db.DB) error {
		d.KeepConnectionWarm()
		d.SetCacheBudget(db.CacheDaemon)
		before, err := readClearing(ctx, d)
		if err != nil {
			return err
		}
		if before.state == "none" {
			return said("nothing waits to be cleared on this copy, and nothing was cleared on it")
		}
		logged := &daemonLog{}
		dm := daemon.New(cfg)
		dm.SetLogger(log.New(logged, "", 0))
		dm.SetDB(d)
		dm.SetOnLeaseHeld(dm.FreshStart)
		start := time.Now()
		dm.RunLeaseHeldStep(ctx)
		end := time.Now()

		logErr := r.printDaemonLog(logged)
		r.printf("the whole step: %d ms", end.Sub(start).Milliseconds())
		clearedAt := logged.when(clearedLine)
		if clearedAt.IsZero() {
			r.printf("no clearing in this run: the step was the re-match of the open items")
		} else {
			r.printf("the clearing: %d ms", clearedAt.Sub(start).Milliseconds())
			r.printf("after it (the note of today's brief and the re-match): %d ms", end.Sub(clearedAt).Milliseconds())
		}
		return errors.Join(logErr, r.printLocks(start, !clearedAt.IsZero()), r.checkCleared(ctx, d, before, !clearedAt.IsZero()))
	})
}

// config is made here and read from nowhere. The daemon writes
// last_briefing.txt into the config's workspace folder, <data root>/<name>, so
// the name is the way from the data root to the folder, and the result is
// checked.
func (r *rehearsal) config() (*config.Config, error) {
	root, err := config.DataRoot()
	if err != nil {
		return nil, at("naming the data folder", err)
	}
	name, err := filepath.Rel(root, r.folder)
	if err != nil {
		return nil, at("naming the workspace", err)
	}
	cfg := &config.Config{ActiveWorkspace: name}
	cfg.Inbox.Enabled = true
	if cfg.WorkspaceDir() != r.folder {
		return nil, said("the workspace folder of the config is not the rehearsal folder")
	}
	return cfg, nil
}

// checkCleared reads what the step left: RunLeaseHeldStep returns nothing.
func (r *rehearsal) checkCleared(ctx context.Context, d *db.DB, before clearing, cleared bool) error {
	after, err := readClearing(ctx, d)
	if err != nil {
		return err
	}
	r.printf("before: %s", before)
	r.printf("after: %s", after)
	switch {
	case after.state != "done" || after.at <= 0 || after.hasReason:
		return said("the Inbox is not cleared")
	case before.state == "pending" && !cleared:
		return said("the Inbox reads as cleared, and the daemon did not say so")
	case before.state == "done" && (cleared || after != before):
		return said("the Inbox was cleared a second time")
	}
	return nil
}

// daemonLog keeps each line of the daemon's log with its time.
type daemonLog struct {
	lines []loggedLine
}

type loggedLine struct {
	at   time.Time
	text string
}

// Write gets one whole line: a log.Logger writes each in one call.
func (l *daemonLog) Write(p []byte) (int, error) {
	l.lines = append(l.lines, loggedLine{at: time.Now(), text: strings.TrimSpace(string(p))})
	return len(p), nil
}

// when is the time of the line text, zero when there is none.
func (l *daemonLog) when(text string) time.Time {
	for _, line := range l.lines {
		if line.text == text {
			return line.at
		}
	}
	return time.Time{}
}

var rematchLine = regexp.MustCompile(`^inbox rules: matched the open items again, \d+ changed$`)

// failedLines start the lines of a failure, with an error's own text after.
var failedLines = []string{"writer lease: ", "briefing: ", "failed to save last briefing time: "}

// printDaemonLog prints the lines that hold no data: the clearing's own (its
// failure is a freshstart.Reason) and the re-match's. Of any other only the
// fixed beginning is shown.
func (r *rehearsal) printDaemonLog(l *daemonLog) error {
	failed := false
	for _, line := range l.lines {
		shown := "a line of another kind (not shown)"
		switch {
		case line.text == clearedLine || rematchLine.MatchString(line.text):
			shown = line.text
		case strings.HasPrefix(line.text, "fresh start: "):
			shown, failed = line.text, true
		case strings.HasPrefix(line.text, "restored last briefing time: "):
			shown = "restored last briefing time"
		default:
			failed = true
			for _, start := range failedLines {
				if strings.HasPrefix(line.text, start) {
					shown = start + "(not shown)"
				}
			}
		}
		r.printf("log: %s", shown)
	}
	if failed {
		return said("the daemon's log tells of a failure")
	}
	return nil
}

// clearingSite begins the call site of the clearing's transaction
// (freshstart.run), as lockmetrics writes it.
const clearingSite = "internal/freshstart."

// printLocks prints every write this process has recorded since start, then
// the clearing's own transaction, which is the number for the plan's limit,
// apart from the longest other one, the re-match's. A run that cleared and
// has no such transaction has no result.
func (r *rehearsal) printLocks(start time.Time, cleared bool) error {
	var events []lockmetrics.Event
	// A full file is renamed to .1 in the middle of a run.
	for _, name := range []string{lockmetrics.FileName + ".1", lockmetrics.FileName} {
		found, err := readLocks(filepath.Join(r.folder, name), start.Truncate(time.Millisecond))
		if err != nil {
			return at("reading the lock metrics", err)
		}
		events = append(events, found...)
	}
	var own, other *lockmetrics.Event
	for i, e := range events {
		r.printf("lock: %s in %s, hold_ms %d, wait_ms %d", e.Kind, e.Site, e.HoldMS, e.WaitMS)
		if e.Kind != lockmetrics.KindTx {
			continue
		}
		longest := &other
		if strings.HasPrefix(e.Site, clearingSite) {
			longest = &own
		}
		if *longest == nil || e.HoldMS > (*longest).HoldMS {
			*longest = &events[i]
		}
	}
	if other != nil {
		r.printf("the longest other transaction (the re-match): hold_ms %d, wait_ms %d, in %s", other.HoldMS, other.WaitMS, other.Site)
	}
	if own != nil {
		r.printf("RESULT, the transaction of the clearing: hold_ms %d, wait_ms %d, in %s", own.HoldMS, own.WaitMS, own.Site)
	} else if cleared {
		return said("the lock metrics do not have the transaction of the clearing")
	}
	return nil
}

func readLocks(path string, since time.Time) ([]lockmetrics.Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []lockmetrics.Event
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		var e lockmetrics.Event
		if err := json.Unmarshal(lines.Bytes(), &e); err != nil {
			return nil, err
		}
		if e.PID == os.Getpid() && !e.TS.Before(since) {
			out = append(out, e)
		}
	}
	return out, lines.Err()
}
